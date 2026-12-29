//go:build baremetal

// The trusted shell family uses synchronous operations on the host's
// mounts. Linux descriptors stay local to the application and the existing
// management filters still apply to both the label and UUID spellings.
package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/hostboot"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	hostFile = 100
	hostDir  = 101
	hostPass = uint64(1) << 62
)

func hostFD(f *description) bool { return f != nil && (f.kind == hostFile || f.kind == hostDir) }

// Resolve from the caller's actual shell directory or an open directory.
// Use Capybara's lexical shell path rules. Only UUID selectors are links.
func (p *process) hostResolve(dir, ptr uint64, out []byte, allowEmpty bool) ([]byte, uint64) {
	var raw [fs.HostPath]byte
	n, e := p.userString(ptr, raw[:])
	if e != 0 {
		return nil, e
	}
	if n == 0 && !allowEmpty {
		return nil, noEntry
	}
	var base []byte
	switch {
	case n != 0 && raw[0] == '/':
		base = []byte("/")
	case int32(dir) == -100:
		base = p.hostCwd.get()
	default:
		f := p.file(dir)
		if f == nil {
			return nil, badFD
		}
		if !hostFD(f) {
			if n != 0 {
				return nil, notDir
			}
			return nil, hostPass
		}
		if f.kind != hostDir && n != 0 {
			return nil, notDir
		}
		base = p.host.path(f)
	}
	if base == nil {
		return nil, staleHandle
	}
	// A missing or non-directory component before ".." cannot silently
	// disappear and redirect a write onto another device.
	for i := 0; i+1 < n; i++ {
		if raw[i] != '.' || raw[i+1] != '.' || i == 0 || raw[i-1] != '/' || i+2 < n && raw[i+2] != '/' {
			continue
		}
		parent := shell.Resolve(base, raw[:i], out)
		if parent == nil {
			return nil, invalid
		}
		st, err := p.hostInfo(parent)
		if err != 0 {
			return nil, err
		}
		if st.mode&0170000 != 0040000 {
			return nil, notDir
		}
	}
	path := shell.Resolve(base, raw[:n], out)
	if path == nil {
		return nil, invalid
	}
	// lstat and readlink see a link only when the selector itself was
	// the final component. A trailing slash, "." or ".." names a directory.
	if n == 0 || raw[n-1] == '/' || raw[n-1] == '.' {
		if target := hostAlias(path, out); target != nil {
			return target, 0
		}
	}
	return path, 0
}

// Distinct names for the same filesystem share the same device and inode.
func hostDevice(v *fs.Volume) uint64 {
	if v == volume {
		return 1
	}
	for i := range units {
		if v == &units[i].volume {
			return uint64(i) + 2
		}
	}
	return 0
}

func hostHash(b []byte) uint64 {
	h := uint64(2166136261)
	for _, c := range b {
		h = uint64(uint32((h ^ uint64(c)) * 16777619))
	}
	return (1 << 32) | h
}

// Firmware entries are immutable until the next update. Runtime views
// appear with their mount. Never replace a user-supplied Unix epoch.
func (st fileStat) dated(ns uint64) fileStat {
	st.accessed, st.modified, st.changed = ns, ns, ns
	return st
}

func hostMountTime(path []byte) uint64 {
	if m, _ := externalMount(path); m != nil {
		return m.mounted
	}
	if v, _ := mountedPath(path); v != nil {
		return v.MountedAt()
	}
	return volume.MountedAt()
}

func (p *process) hostInfo(path []byte) (fileStat, uint64) {
	if hostDirectory(path) {
		when := volume.MountedAt()
		if string(path) == "/bin" || len(path) >= 4 && string(path[:4]) == "/etc" {
			when = timeClient.Built * 1e9
		}
		return fileStat{mode: 0040555, device: 1, ino: hostHash(path)}.dated(when), 0
	}
	if program := hostBinary(path); program != nil {
		return fileStat{mode: 0100555, device: 1, ino: hostHash(path), size: uint64(len(program)), sparse: true}.dated(timeClient.Built * 1e9), 0
	}
	if hostMountFile(path) {
		return fileStat{mode: 0100444, device: 1, ino: hostHash(path)}.dated(volume.MountedAt()), 0
	}
	var f description
	if p.virtual(path, &f) {
		return p.statData(&f), 0
	}
	if m, rel := externalMount(path); m != nil {
		var item fs.HostEntry
		ino, r := m.StatInode(rel, &item)
		if r != fs.OK {
			return fileStat{}, fileError(r)
		}
		mode := uint64(0100000) | item.Mode&0777
		if item.Mode&fs.HostDir != 0 {
			mode = 0040000 | item.Mode&0777
		}
		if len(rel) == 0 {
			item.Modified = m.mounted
		}
		return fileStat{device: uint64(m.index + 1), ino: ino, mode: mode, size: item.Size}.dated(item.Modified), 0
	}
	if d, rel := mountedPath(path); d != nil && reservedHostPath(d, rel) {
		if _, block := d.BlockPath(rel); !block {
			return fileStat{}, noEntry
		}
	}
	var one [1]fs.HostEntry
	n := hostList(path, one[:], true, false)
	if n != 1 {
		if n == 0 {
			return fileStat{}, noEntry
		}
		return fileStat{}, n
	}
	item := &one[0]
	st := fileStat{mode: item.Mode & 0777, size: item.Size, ino: hostHash(path), device: 1,
		accessed: item.Modified, modified: item.Modified, changed: item.Modified}
	switch {
	case item.Mode&fs.HostDir != 0:
		st.mode |= 0040000
	case item.Mode&fs.HostBlock != 0:
		st.mode |= 0060000
		st.sparse = true // a volume listing does not own the blocks it describes
	default:
		st.mode |= 0100000
	}
	if string(path) == "/mnt" || string(path) == "/mnt/by-uuid" {
		st = st.dated(volume.MountedAt())
	} else if d, rel := mountedPath(path); d != nil {
		st.device = hostDevice(d)
		if len(rel) == 0 {
			st.ino = 1
			st = st.dated(d.MountedAt())
		} else if _, block := d.BlockPath(rel); block {
			st.ino = hostHash(rel)
			st = st.dated(d.MountedAt())
		} else if entry, r := d.Stat(rel); r == fs.OK {
			st.ino = uint64(entry.Number) + 1
		}
	}
	return st, 0
}

func (p *process) hostIO(f *description, addr, count, off uint64, write, advance bool) uint64 {
	if f.kind == hostDir {
		return isDir
	}
	name := p.host.path(f)
	if name == nil {
		return staleHandle
	}
	if count == 0 {
		return 0
	}
	t, rel, e := hostMountAt(name)
	if e != 0 {
		return e
	}
	if t.disk != nil {
		if _, blocks := t.disk.BlockPath(rel); blocks {
			return accessDenied
		}
	}
	access, op := uint64(vm.Write), uint64(fs.HostRead)
	if write {
		if e = t.writable(rel); e != 0 {
			return e
		}
		access, op = vm.Read, fs.HostWrite
		if f.flags&appendFile != 0 {
			st, err := p.hostInfo(name)
			if err != 0 {
				return err
			}
			off = st.size
		}
	}
	count = min(count, fs.MaxSize)
	b := p.user(addr, count, access)
	if b == nil && count != 0 {
		return badAddress
	}
	n, r := t.io(rel, op, off, b)
	if r != fs.OK {
		return fileError(r)
	}
	if advance {
		f.pos = off + uint64(n)
	}
	return uint64(n)
}

func (p *process) hostEntries(dir []byte) uint64 {
	var n uint64
	if string(dir) == "/bin" {
		n = p.host.listBin()
	} else if hostDirectory(dir) {
		n = p.virtualList(dir, 0)
	} else if string(dir) == "/mnt" || string(dir) == "/mnt/by-uuid" {
		n = hostMountEntries(p.host.list[:], string(dir) == "/mnt/by-uuid", true)
	} else {
		n = hostList(dir, p.host.list[:], false, false)
		if d, rel := mountedPath(dir); d == volume && len(rel) == 0 && n < uint64(len(p.host.list)) {
			// Omit physical entries shadowed by this shell's virtual root.
			k := 0
			for i := range int(n) {
				entry := &p.host.list[i]
				name := entry.Name[:nameSize(&entry.Name)]
				switch string(name) {
				case "bin", "dev", "proc", "etc":
					continue
				case "mnt":
					if string(dir) != "/" {
						continue
					}
				}
				p.host.list[k] = *entry
				k++
			}
			n = uint64(k)
			if string(dir) == "/" {
				n = p.virtualList(dir, n)
			}
		}
	}
	return n
}

func hostRecordSize(nameLen int) uint64 { return uint64(19+nameLen+1+7) &^ 7 }

// A WFS2 directory has no file payload. Report the logical length of its
// visible getdents64 stream, including . and .., without charging disk
// blocks. Only stat calls enumerate here. hostDents uses hostInfo while
// walking this same scratch list and must not replace it mid-iteration.
func (p *process) putHostStat(call uint64, path []byte, st fileStat, addr uint64) uint64 {
	// External filesystems supply their own directory sizes. Avoid reading
	// an entire external directory just to stat its parent or change into it.
	if st.mode&0170000 == 0040000 && st.device <= uint64(len(units)+1) {
		n := p.hostEntries(path)
		if int64(n) < 0 {
			return n
		}
		st.sparse = true
		st.size = hostRecordSize(1) + hostRecordSize(2)
		for i := range n {
			st.size += hostRecordSize(nameSize(&p.host.list[i].Name))
		}
	}
	return p.putStat(call, st, addr)
}

func (p *process) hostDents(f *description, addr, size uint64) uint64 {
	if f.kind != hostDir {
		return notDir
	}
	if f.size != 0 && f.pos >= uint64(f.size) {
		return 0
	}
	dir := p.host.path(f)
	if dir == nil {
		return staleHandle
	}
	var start, n uint64
	m, rel := externalMount(dir)
	if m != nil {
		if f.pos > 2 {
			start = f.pos - 2
		}
		count, r := m.ReadDir(rel, start, p.host.list[:], p.host.inodes[:])
		if r != fs.OK {
			return fileError(r)
		}
		n = start + uint64(count)
		if count < len(p.host.list) {
			f.size = int(n) + 2
		}
	} else {
		n = p.hostEntries(dir)
		if int64(n) < 0 {
			return n
		}
		f.size = int(n) + 2
	}
	done := uint64(0)
	for f.pos < n+2 {
		var typ byte
		var name []byte
		switch f.pos {
		case 0:
			name = []byte(".")
		case 1:
			name = []byte("..")
		default:
			item := &p.host.list[f.pos-2-start]
			name = item.Name[:nameSize(&item.Name)]
		}
		need := hostRecordSize(len(name))
		if need > size-done {
			if done == 0 {
				return invalid
			}
			break
		}
		var ino uint64
		if m != nil && f.pos >= 2 {
			i := f.pos - 2 - start
			ino, typ = p.host.inodes[i], 8
			if p.host.list[i].Mode&fs.HostDir != 0 {
				typ = 4
			}
		} else {
			var buf, link [fs.HostPath]byte
			path := shell.Resolve(dir, name, buf[:])
			if path == nil {
				return longName
			}
			if f.pos >= 2 && (hostAlias(path, link[:]) != nil || underFD(path) || string(path) == "/proc/self/exe") {
				ino, typ = hostHash(path), 10
			} else {
				st, err := p.hostInfo(path)
				if err != 0 {
					return err
				}
				ino, typ = st.ino, byte(st.mode>>12)
			}
		}
		b := p.user(addr+done, need, vm.Write)
		if b == nil {
			return badAddress
		}
		clear(b)
		*(*uint64)(unsafe.Pointer(&b[0])) = ino
		*(*uint64)(unsafe.Pointer(&b[8])) = f.pos + 1
		b[16], b[17], b[18] = byte(need), byte(need>>8), typ
		copy(b[19:], name)
		done += need
		f.pos++
	}
	return done
}

func (p *process) hostOpen(path []byte, flags, mode uint64) uint64 {
	if p.freeFD(0) == tooManyFiles {
		return tooManyFiles
	}
	if flags&pathOnly != 0 {
		flags &= pathOnly | directoryOnly | noFollow | closeOnExec
	}
	if flags&3 == 3 {
		return invalid
	}
	if flags&(createFile|truncateFile) != 0 {
		// The process can have a free descriptor even when other processes
		// in the family are using every open description. Check both before
		// creating or truncating anything. Only CPU 0 runs host operations.
		free := false
		for i := range p.app.files {
			if p.app.files[i].refs == 0 {
				free = true
				break
			}
		}
		if !free {
			return tooManyFiles
		}
	}
	if program := hostBinary(path); program != nil {
		if flags&(3|createFile|truncateFile) != 0 {
			return readOnlyFS
		}
		if flags&directoryOnly != 0 {
			return notDir
		}
		fd := p.newFile(executableFile, flags, len(virtualFiles))
		if f := p.file(fd); f != nil {
			f.program = program
			p.host.paths[-1-f.owner].set(path)
		}
		return fd
	}
	st, e := p.hostInfo(path)
	if e == 0 && flags&(createFile|exclusiveFile) == createFile|exclusiveFile {
		return exists
	}
	if e == noEntry && flags&createFile != 0 {
		if flags&directoryOnly != 0 {
			return invalid
		}
		t, rel, why := hostWrite(path)
		if why != 0 {
			return why
		}
		if why := t.create(rel, false, mode&^p.umask); why != fs.OK {
			return fileError(why)
		}
		st, e = p.hostInfo(path)
		flags &^= truncateFile
	}
	if e != 0 {
		return e
	}
	kind := hostFile
	if st.mode&0170000 == 0060000 {
		return accessDenied
	}
	if st.mode&0170000 == 0040000 {
		kind = hostDir
	} else if flags&directoryOnly != 0 {
		return notDir
	}
	if flags&(3|truncateFile) != 0 {
		if kind == hostDir {
			return isDir
		}
		t, rel, r := hostWrite(path)
		if r != 0 {
			return r
		}
		if flags&truncateFile != 0 {
			if _, why := t.io(rel, fs.HostResize, 0, nil); why != fs.OK {
				return fileError(why)
			}
		}
	}
	fd := p.newFile(kind, flags&^(createFile|exclusiveFile|truncateFile), 0)
	if f := p.file(fd); f != nil {
		p.host.paths[-1-f.owner].set(path)
	}
	return fd
}

// Supply the procfs data df actually consumes. Format the real mount list
// once per open. Never count an alias as a second device.
func (p *process) hostMountTable(path []byte, flags uint64) uint64 {
	if flags&directoryOnly != 0 {
		return notDir
	}
	if flags&(3|createFile|truncateFile) != 0 {
		return readOnlyFS
	}
	fd := p.newFile(bundleFile, flags, len(virtualFiles))
	f := p.file(fd)
	if f == nil {
		return fd
	}
	ref := &p.host.paths[-1-f.owner]
	ref.set(path)
	data := ref.data[ref.n:]
	info := string(path) == "/proc/self/mountinfo"
	for i := 0; i < mountCount(); i++ {
		kind, opts := "wfs2", "rw"
		if m := externalAt(i); m != nil {
			kind = m.System()
			if m.ReadOnly() {
				opts = "ro"
			}
		} else if d := mountStore(i); d == nil {
			continue
		} else if d.files.ReadOnly() {
			opts = "ro"
		}
		var buf [64]byte
		key := mountName(i, false)
		var where []byte
		if i == 0 {
			key, where = hostBytes("main"), hostBytes("/")
		} else if key != nil {
			where = mountPoint(key, buf[:])
		} else {
			// A duplicate label can still have a unique UUID.
			key = mountName(i, true)
			if key == nil {
				continue
			}
			n := copy(buf[:], "/mnt/by-uuid/")
			where = buf[:n+copy(buf[n:], key)]
		}
		if len(data)-f.size < len(where)+len(key)+len(kind)+48 {
			data = p.host.extendTable(f, data[:f.size])
			if data == nil {
				p.closeFD(fd)
				return tooManyFiles
			}
		}
		if info {
			id := uint64(i + 1)
			f.size += decimal(data[f.size:], id)
			f.size += copy(data[f.size:], " 0 0:")
			f.size += decimal(data[f.size:], id)
			f.size += copy(data[f.size:], " / ")
			f.size += copy(data[f.size:], where)
			f.size += copy(data[f.size:], " ")
			f.size += copy(data[f.size:], opts)
			f.size += copy(data[f.size:], " - ")
			f.size += copy(data[f.size:], kind)
			f.size += copy(data[f.size:], " ")
		}
		f.size += copy(data[f.size:], "/dev/")
		f.size += copy(data[f.size:], key)
		f.size += copy(data[f.size:], " ")
		if !info {
			f.size += copy(data[f.size:], where)
			f.size += copy(data[f.size:], " ")
			f.size += copy(data[f.size:], kind)
			f.size += copy(data[f.size:], " ")
		}
		f.size += copy(data[f.size:], opts)
		if !info {
			f.size += copy(data[f.size:], " 0 0")
		}
		f.size += copy(data[f.size:], "\n")
	}
	f.program = data[:f.size]
	return fd
}

func (p *process) hostSpace(path []byte, addr uint64) uint64 {
	if hostDirectory(path) || hostBinary(path) != nil || string(path) == "/mnt" || string(path) == "/mnt/by-uuid" {
		path = []byte("/")
	}
	t, rel, e := hostMountAt(path)
	if e != 0 {
		return e
	}
	device, magic := uint64(0), uint64(0x32534657)
	if m := t.media; m != nil {
		device = uint64(m.index + 1)
		switch m.System() {
		case "exFAT":
			magic = 0x2011bab0
		case "NTFS":
			magic = 0x5346544e
		case "ext4":
			magic = 0xef53
		case "APFS":
			magic = 0x42535041
		}
	} else {
		device = hostDevice(t.disk)
		if _, block := t.disk.BlockPath(rel); block {
			rel = nil
		}
	}
	var data [5]uint64
	b := unsafe.Slice((*byte)(unsafe.Pointer(&data[0])), 40)
	if _, err := t.io(rel, fs.HostSpace, 0, b); err != fs.OK {
		return fileError(err)
	}
	out := p.words(addr, 15, vm.Write)
	if out == nil {
		return badAddress
	}
	clear(out)
	out[0], out[1] = magic, fs.BlockSize
	out[2], out[3], out[4], out[5], out[6] = data[0], data[1], data[1], data[2], data[3]
	out[7], out[8], out[9] = device, data[4], fs.BlockSize
	if t.readOnly() {
		out[10] = 1
	}
	return 0
}

func (p *process) hostAttr(path []byte, n, val uint64) uint64 {
	t, rel, e := hostWrite(path)
	if e != 0 {
		return e
	}
	st, e := p.hostInfo(path)
	if e != 0 {
		return e
	}
	mode, mtime := st.mode&0777, st.modified
	switch n {
	case 52, 53, 452:
		mode = val & 0777
	case 88:
		if val == 0 {
			mtime = fileTime()
		} else {
			ts := p.words(val, 4, vm.Read)
			if ts == nil {
				return badAddress
			}
			switch ts[3] {
			case 1<<30 - 1:
				mtime = fileTime()
			case 1<<30 - 2:
				return 0
			default:
				if ts[3] >= 1e9 {
					return invalid
				}
				mtime = ts[2]*1e9 + ts[3]
			}
		}
	case 54, 55:
		if uint32(val) != 0 && uint32(val) != ^uint32(0) || uint32(val>>32) != 0 && uint32(val>>32) != ^uint32(0) {
			return notPermitted
		}
		return 0
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(&mtime)), 8)
	_, r := t.io(rel, fs.HostAttrs, mode, b)
	return fileError(r)
}

func (p *process) hostOp(n, a, b, c, d, e uint64) uint64 {
	var buf [fs.HostPath]byte
	switch n {
	case 17:
		dir := p.hostCwd.get()
		if dir == nil {
			return staleHandle
		}
		// Report the physical path to getcwd users such as pwd and df,
		// preserving the original selector in the live mount reference.
		if key, rel := guest.SplitMount(dir); len(key) > len(guest.ByUUID) && string(key[:len(guest.ByUUID)]) == guest.ByUUID {
			if mount := hostAlias(dir[:len(guest.MountRoot)+len(key)], buf[:]); mount != nil {
				dir = shell.Resolve(mount, rel, buf[:])
				if dir == nil {
					return longName
				}
			}
		}
		k := uint64(len(dir) + 1)
		if b < k {
			return ^uint64(33)
		}
		out := p.user(a, k, vm.Write)
		if out == nil {
			return badAddress
		}
		copy(out, dir)
		out[k-1] = 0
		return k
	case 36: // no symlinks in the shell namespace
		return noOperation
	case 43, 45, 49:
		a, b, c = atCWD, a, b
	case 44, 46, 47, 50, 52, 55, 61, 62, 80, 82, 83:
		f := p.file(a)
		if !hostFD(f) {
			return hostPass
		}
		if f.flags&pathOnly != 0 && n != 80 && n != 50 {
			return badFD
		}
		path := p.host.path(f)
		if path == nil {
			return staleHandle
		}
		switch n {
		case 44:
			return p.hostSpace(path, b)
		case 46:
			if !f.permitsIO(true) {
				return badFD
			}
			t, rel, err := hostWrite(path)
			if err != 0 {
				return err
			}
			_, r := t.io(rel, fs.HostResize, b, nil)
			return fileError(r)
		case 47:
			return noOperation
		case 50:
			if f.kind != hostDir {
				return notDir
			}
			p.hostCwd.set(path)
			return 0
		case 52:
			return p.hostAttr(path, n, b)
		case 55:
			return p.hostAttr(path, n, uint64(uint32(b))|c<<32)
		case 61:
			return p.hostDents(f, b, c)
		case 62:
			pos := b
			switch c {
			case 0:
			case 1:
				pos += f.pos
			case 2:
				st, err := p.hostInfo(path)
				if err != 0 {
					return err
				}
				pos += st.size
			default:
				return invalid
			}
			if int64(pos) < 0 {
				return invalid
			}
			f.pos = pos
			return pos
		case 80:
			st, err := p.hostInfo(path)
			if err != 0 {
				return err
			}
			return p.putHostStat(n, path, st, b)
		case 82, 83:
			return 0
		}
	case 291:
		c, d = e, c
	case 54:
		c, d = uint64(uint32(c))|d<<32, e
	}
	empty := d&0x1000 != 0 && (n == 79 || n == 291 || n == 88 || n == 439 || n == 452 || n == 54)
	var path []byte
	var err uint64
	if b == 0 && (empty || n == 88) {
		if int32(a) == -100 {
			path = p.hostCwd.get()
		} else if f := p.file(a); hostFD(f) {
			path = p.host.path(f)
		} else {
			return hostPass
		}
	} else {
		path, err = p.hostResolve(a, b, buf[:], empty)
		if err != 0 {
			return err
		}
	}
	if path == nil {
		return staleHandle
	}
	// Reuse Capybara's virtual process files and synthetic devices.
	if hostMountFile(path) {
		switch n {
		case 56:
			return p.hostMountTable(path, c)
		case 79, 291:
			return p.putStat(n, fileStat{ino: hostHash(path), mode: 0100444, device: 1}.dated(volume.MountedAt()), c)
		case 48, 439:
			if c&3 != 0 {
				return accessDenied
			}
			return 0
		case 78:
			return invalid
		}
		return readOnlyFS
	}
	if n == 78 || (n == 79 || n == 291) && d&0x100 != 0 {
		var dst [fs.HostPath]byte
		if target := hostAlias(path, dst[:]); target != nil {
			if n == 78 {
				return p.putLink(target, c, d)
			}
			return p.putStat(n, fileStat{ino: hostHash(path), mode: 0120777, size: uint64(len(target)), device: 1}.dated(hostMountTime(path)), c)
		}
	}
	if hostBinary(path) == nil {
		if result := p.hostVirtual(path, n, c, d); result != hostPass {
			return result
		}
	}
	switch n {
	case 56:
		return p.hostOpen(path, c, d)
	case 43:
		return p.hostSpace(path, c)
	case 34, 35, 45:
		t, rel, why := hostWrite(path)
		if why != 0 {
			return why
		}
		switch n {
		case 34:
			return fileError(t.create(rel, true, c&^p.umask))
		case 35:
			if c&^0x200 != 0 {
				return invalid
			}
			op := uint64(fs.HostUnlink)
			if c == 0x200 {
				op = fs.HostRmdir
			}
			_, r := t.io(rel, op, 0, nil)
			return fileError(r)
		default:
			_, r := t.io(rel, fs.HostResize, c, nil)
			return fileError(r)
		}
	case 38, 276:
		if n == 276 && e&^1 != 0 {
			return invalid
		}
		var dst [fs.HostPath]byte
		to, err := p.hostResolve(c, d, dst[:], false)
		if err != 0 {
			return err
		}
		t, rel, why := hostWrite(path)
		if why != 0 {
			return why
		}
		target, dest, why := hostWrite(to)
		if why != 0 {
			return why
		}
		return t.rename(rel, target, dest, n != 276 || e == 0)
	}
	st, why := p.hostInfo(path)
	if why != 0 {
		return why
	}
	switch n {
	case 79, 291:
		return p.putHostStat(n, path, st, c)
	case 49:
		if st.mode&0170000 != 0040000 {
			return notDir
		}
		p.hostCwd.set(path)
		return 0
	case 48, 439:
		if c&^7 != 0 {
			return invalid
		}
		if c&1 != 0 && st.mode&0111 == 0 {
			return accessDenied
		}
		if c&2 != 0 {
			if m, _ := externalMount(path); m != nil {
				if m.ReadOnly() {
					return readOnlyFS
				}
				if st.mode&0222 == 0 {
					return accessDenied
				}
				return 0
			}
			_, _, err := hostWrite(path)
			return err
		}
		return 0
	case 78:
		return invalid
	case 88, 53, 54, 452:
		return p.hostAttr(path, n, c)
	}
	return unsupported
}

// Model UUID selectors as virtual symlinks for Linux directory walkers.
// A recursive ls or du on / must not descend into / a second time.
func hostAlias(path, buf []byte) []byte {
	const prefix = "/mnt/by-uuid/"
	if len(path) <= len(prefix) || string(path[:len(prefix)]) != prefix {
		return nil
	}
	if m, rel := externalMount(path); m != nil && len(rel) == 0 {
		if alias := mountName(m.index, false); alias != nil {
			return mountPoint(alias, buf)
		}
		return nil
	}
	volumeAt, rel := mountedPath(path)
	if volumeAt == nil || len(rel) != 0 {
		return nil
	}
	if volumeAt == volume {
		return buf[:copy(buf, "/")]
	}
	for i := range units {
		if volumeAt == &units[i].volume {
			if alias := mountName(i+1, false); alias != nil {
				return mountPoint(alias, buf)
			}
		}
	}
	return nil
}

func nameSize(name *[fs.HostName]byte) int {
	n := 0
	for n < len(name) && name[n] != 0 {
		n++
	}
	return n
}

func (s *hostSession) listBin() uint64 {
	var n uint64
	for _, group := range [...][]string{hostboot.Applets[:], hostboot.Names[1:], hostboot.Management[:]} {
		for _, name := range group {
			program := hostProgram(hostBytes(name))
			if len(program) == 0 {
				continue
			}
			entry := &s.list[n]
			*entry = fs.HostEntry{Mode: 0555, Size: uint64(len(program))}
			copy(entry.Name[:], name)
			n++
		}
	}
	return n
}
