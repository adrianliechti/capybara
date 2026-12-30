//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A discovery slot can change when a cable moves. Translate both the
// filesystem's mount name and its UUID here, including for the launcher.
func mountStore(i int) *volumeStore {
	if i == 0 {
		if volume.Mounted() {
			return store
		}
	} else if i <= len(units) {
		if u := &units[i-1]; u.usable() && !u.reserved && u.volume.Mounted() {
			return &u.store
		}
	}
	return nil
}

func (d *volumeStore) key(uuid bool) []byte {
	if uuid {
		if d.files.UUID.Valid() {
			return d.files.UUID[:]
		}
		return nil
	}
	if d.unit == nil {
		return unsafe.Slice(unsafe.StringData("/"), 1)
	}
	return d.unit.mountName()
}

// If two disks have the same label or a cloned UUID, that selector is
// ambiguous. Never fall back to the first disk in enumeration order.
func lookupAny(key []byte, uuid bool) (*volumeStore, *external) {
	if len(key) == 0 {
		return nil, nil
	}
	if !uuid && string(key) == "/" {
		return mountStore(0), nil
	}
	var found *volumeStore
	var other *external
	for i := 0; i < mountCount(); i++ {
		d, m := mountStore(i), externalAt(i)
		if d != nil && string(d.key(uuid)) == string(key) || m != nil && string(m.key(uuid)) == string(key) {
			if found != nil || other != nil {
				return nil, nil
			}
			found, other = d, m
		}
	}
	return found, other
}

func lookupMount(key []byte, uuid bool) *volumeStore {
	s, _ := lookupAny(key, uuid)
	return s
}

func mountedStore(selector []byte) *volumeStore {
	if len(selector) > len(guest.ByUUID) && string(selector[:len(guest.ByUUID)]) == guest.ByUUID {
		return lookupMount(selector[len(guest.ByUUID):], true)
	}
	return lookupMount(selector, false)
}

func mountedPath(path []byte) (*fs.Volume, []byte) {
	key, rest := guest.SplitMount(path)
	if d := mountedStore(key); d != nil {
		return d.files, rest
	}
	return nil, nil
}

func mountName(i int, uuid bool) []byte {
	if i == 0 && !uuid {
		return nil // /mnt contains secondary mounts and the UUID index
	}
	if m := externalAt(i); m != nil {
		if key := m.key(uuid); lookupExternal(key, uuid) == m {
			return key
		}
	}
	if d := mountStore(i); d != nil {
		if name := d.key(uuid); lookupMount(name, uuid) == d {
			return name
		}
	}
	return nil
}

// Use the same absolute mount paths in disk and in structured status.
func mountPoint(key, buf []byte) []byte {
	if string(key) == "/" {
		return key
	}
	n := copy(buf, guest.MountRoot)
	return buf[:n+copy(buf[n:], key)]
}

func (u *unit) mountSelector(buf []byte) int {
	if key := u.mountName(); lookupMount(key, false) == &u.store {
		return copy(buf, key)
	}
	if id := u.store.key(true); lookupMount(id, true) == &u.store {
		n := copy(buf, guest.ByUUID)
		return n + copy(buf[n:], id)
	}
	return 0
}

func (u *unit) volumePrefix(buf []byte) int {
	n := copy(buf, guest.MountRoot)
	l := u.mountSelector(buf[n:])
	if l == 0 {
		return 0
	}
	n += l
	return n + copy(buf[n:], "/"+guest.VolumeDir)
}

func listMounts(uuid bool) {
	if !uuid {
		printText("by-uuid/\n")
	}
	for i := 0; i < mountCount(); i++ {
		if name := mountName(i, uuid); name != nil {
			printBytes(name)
			printText("/\n")
		}
	}
}

// Require a canonical path here even if the client has checked it already.
// In particular no alternate spelling may expose a management credential.
func hostPath(name []byte, admin bool) (*fs.Volume, []byte, uint64) {
	d, path := mountedPath(name)
	if d == nil {
		return nil, nil, noEntry
	}
	for i, ch := range path {
		if ch == '/' && (i == 0 || i == len(path)-1 || path[i-1] == '/') {
			return nil, nil, invalid
		}
	}
	if fs.ManagementFile(path) || d == volume && fs.Setting(path) || !admin && d == volume && (fs.AdminTree(path) || savedGuest(path) != nil) {
		return nil, nil, accessDenied
	}
	return d, path, 0
}

// Resolve the target disk first, so the UUID alias has the same rules.
func savedGuest(path []byte) []byte {
	n := len(path) - len(guest.Suffix)
	if n > 0 && string(path[n:]) == guest.Suffix && !isPath(path) {
		return path[:n]
	}
	return nil
}

func activeSettings(path []byte) bool {
	name := savedGuest(path)
	if name == nil {
		return false
	}
	for _, q := range processes {
		if q != nil && string(nameOf(&q.name)) == string(name) {
			return true
		}
	}
	for i := range revivals {
		if string(nameOf(&revivals[i].name)) == string(name) {
			return true
		}
	}
	return false
}

func validSettings(name, data []byte) bool {
	var config guest.Config
	return guest.InstanceName(name) && config.Parse(data) == ""
}

func (p *process) hostFiles(t *thread) uint64 {
	x := &t.x
	op, instance := uint64(uint32(x[1])), uint32(x[1]>>fs.HostInstanceShift)
	var file [fs.HostPath]byte
	n, err := p.userString(x[2], file[:])
	if err != 0 {
		return err
	}
	name := file[:n]
	m, path := externalMount(name)
	if instance != 0 && (m == nil || m.instance != instance || !p.admin) {
		return noEntry
	}
	if !p.admin && !p.inspect && !p.hostSystem() {
		if p.config.Run == nil {
			if !p.config.Project.AllowsInput(name) {
				return accessDenied
			}
		} else if p.binding(name, op) == nil {
			return accessDenied
		}
	}
	if op == fs.HostStat || op == fs.HostList || op == fs.HostReadDir {
		const stride = uint64(unsafe.Sizeof(fs.HostEntry{}))
		b := p.user(x[4], x[5], vm.Write)
		if x[5] < stride || x[5]%stride != 0 || b == nil || x[4]&7 != 0 {
			return badAddress
		}
		list := unsafe.Slice((*fs.HostEntry)(unsafe.Pointer(&b[0])), x[5]/stride)
		if op == fs.HostReadDir {
			// Nonzero instances were checked against this mount and the
			// caller's administrative access before touching the buffer.
			if instance == 0 {
				return accessDenied
			}
			n, r := m.ReadDir(path, x[3], list, nil)
			if r != fs.OK {
				return fileError(r)
			}
			return uint64(n)
		}
		return hostList(name, list, op == fs.HostStat, p.admin)
	}
	if m != nil {
		if !p.admin {
			return accessDenied
		}
		if op == fs.HostConfig {
			return 0
		}
		if op == fs.HostRename || op == fs.HostReplace {
			var target [fs.HostPath]byte
			n, err := p.userString(x[4], target[:])
			if err != 0 {
				return err
			}
			dest, to := externalMount(target[:n])
			if m != dest {
				return ^uint64(17)
			}
			if len(path) == 0 || len(to) == 0 {
				return accessDenied
			}
			return fileError(m.Rename(path, to, op == fs.HostReplace, fileTime()))
		}
		data, err := p.hostBuffer(op, x[4], x[5])
		if err != 0 {
			return err
		}
		n, r := m.HostIO(op, path, x[3], data, fileTime())
		if r != fs.OK {
			return fileError(r)
		}
		return uint64(n)
	}
	// The kernel limits the local status tool to reads. It needs the
	// same saved guest files that the SSH inventory can see.
	savedReport := false
	if p.hostSystem() {
		disk, rel := mountedPath(name)
		if op != fs.HostRead || disk != volume || savedGuest(rel) == nil {
			return accessDenied
		}
		savedReport = true
	}
	d, path, err := hostPath(name, p.admin || p.inspect || savedReport)
	if err != 0 {
		return err
	}
	var saved []byte
	if d == volume {
		saved = savedGuest(path)
	}
	if op == fs.HostConfig {
		if saved != nil {
			return 1
		}
		return 0
	}
	if saved != nil {
		switch op {
		case fs.HostUnlink, fs.HostRename, fs.HostReplace:
			if activeSettings(path) {
				return busy
			}
		case fs.HostWrite, fs.HostAppend, fs.HostResize, fs.HostMkdir:
			return accessDenied // the server commits the whole file on close
		}
	}
	if _, blocks := d.BlockPath(path); blocks {
		if op != fs.HostSpace {
			return accessDenied
		}
		path = nil
	}
	if len(path) == 0 && op != fs.HostSpace {
		return accessDenied
	}
	if op == fs.HostRename || op == fs.HostReplace {
		var target [fs.HostPath]byte
		n, err := p.userString(x[4], target[:])
		if err != 0 {
			return err
		}
		if !p.admin && p.binding(name, op) != p.binding(target[:n], op) {
			return accessDenied
		}
		if other, _ := externalPath(target[:n]); other != nil {
			return ^uint64(17)
		}
		dest, to, err := hostPath(target[:n], p.admin)
		if err != 0 {
			return err
		}
		if d != dest {
			return ^uint64(17)
		} // EXDEV
		if _, blocks := dest.BlockPath(to); blocks || len(to) == 0 {
			return accessDenied
		}
		// Editors normally save a temporary file and rename it into
		// place. Check the actual source while host operations serialize.
		if saved := savedGuest(to); d == volume && saved != nil {
			text, result := d.Read(path)
			if result != fs.OK {
				return fileError(result)
			}
			if !validSettings(saved, text) {
				return invalid
			}
		}
		if op == fs.HostReplace {
			return fileError(d.ReplaceFile(path, to))
		}
		return fileError(d.Rename(path, to))
	}
	data, err := p.hostBuffer(op, x[4], x[5])
	if err != 0 {
		return err
	}
	if saved != nil && (op == fs.HostPut || op == fs.HostCreate) && !validSettings(saved, data) {
		return invalid
	}
	n, why := d.HostIO(op, path, x[3], data, fileTime())
	if why != fs.OK {
		return fileError(why)
	}
	return uint64(n)
}

func (p *process) hostBuffer(op, address, length uint64) ([]byte, uint64) {
	if length > fs.HostPutLimit {
		return nil, ^uint64(26)
	}
	mode := uint64(vm.Read)
	if op == fs.HostRead || op == fs.HostSpace {
		mode = vm.Write
	}
	data := p.user(address, length, mode)
	if data == nil && length != 0 {
		return nil, badAddress
	}
	return data, 0
}

// Only the trusted host shell and the SSH file service see external
// mounts. Guest inputs and bind mounts still resolve through WFS2 alone.
func hostMountEntries(list []fs.HostEntry, uuid, includeMedia bool) uint64 {
	n := 0
	if !uuid {
		list[0].Directory([]byte("by-uuid"))
		list[0].Mode = fs.HostDir | 0555
		n++
	}
	for i := 0; i < mountCount() && n < len(list); i++ {
		if !includeMedia && mountStore(i) == nil {
			continue
		}
		if disk := mountName(i, uuid); disk != nil {
			list[n].Directory(disk)
			n++
		}
	}
	return uint64(n)
}

func hostList(name []byte, list []fs.HostEntry, stat, admin bool) uint64 {
	root := string(name) == "/"
	uuid := string(name) == "/mnt/by-uuid"
	if string(name) == "/mnt" || uuid {
		if stat {
			list[0].Directory(name)
			list[0].Mode = fs.HostDir | 0555
			return 1
		}
		return hostMountEntries(list, uuid, admin)
	}
	if m, path := externalMount(name); m != nil {
		if !admin {
			return accessDenied
		}
		if stat {
			if r := m.Stat(path, &list[0]); r != fs.OK {
				return fileError(r)
			}
			if len(path) == 0 {
				list[0].Directory(name)
				if m.ReadOnly() {
					list[0].Mode &^= 0222
				}
			}
			list[0].Instance = m.instance
			list[0].GroupWrites = !m.ReadOnly() && m.System() == "APFS"
			return 1
		}
		n, r := m.List(path, list, nil)
		if r == fs.Full {
			return ^uint64(74) // EOVERFLOW, retry with indexed directory reads
		}
		if r != fs.OK {
			return fileError(r)
		}
		return uint64(n)
	}
	d, path, err := hostPath(name, admin)
	if err != 0 {
		return err
	}
	if child, blocks := d.BlockPath(path); blocks {
		if len(child) != 0 {
			if _, n := d.NextBlock(0, child, &list[0]); n == 0 {
				return noEntry
			}
			if !stat {
				return fileError(fs.NotDirectory)
			}
			return 1
		}
		if stat {
			list[0].Directory(path)
			list[0].Mode = fs.HostDir | 0555
			return 1
		}
		at := 0
		for i := range list {
			next, n := d.NextBlock(at, nil, &list[i])
			if n == 0 {
				return uint64(i)
			}
			at = next
		}
		return uint64(len(list))
	}
	if stat {
		if len(path) == 0 {
			list[0].Directory(name)
		} else {
			f, why := d.Stat(path)
			if why != fs.OK {
				return fileError(why)
			}
			d.Describe(&list[0], f)
		}
		return 1
	}
	dir, why := d.Directory(path)
	if why != fs.OK {
		return fileError(why)
	}
	n := 0
	if root {
		list[n].Directory([]byte("mnt"))
		list[n].Mode = fs.HostDir | 0555
		n++
	}
	if dir == 0 && n < len(list) {
		if _, ok := d.BlockPath([]byte(fs.VolumeDir)); ok {
			list[n].Directory([]byte(fs.VolumeDir))
			list[n].Mode = fs.HostDir | 0555
			n++
		}
	}
	for i := 1; i <= fs.MaxFiles && n < len(list); i++ {
		f, ok := d.In(dir, i)
		if !ok || dir == 0 && (fs.ManagementFile(f.Name) || d == volume && fs.Setting(f.Name) || !admin && d == volume && (fs.AdminTree(f.Name) || savedGuest(f.Name) != nil)) || root && string(f.Name) == "mnt" {
			continue
		}
		d.Describe(&list[n], f)
		n++
	}
	return uint64(n)
}
