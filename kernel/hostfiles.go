//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The OS and its clients share the same mount names. Only a disk with a
// filesystem prepared by Capybara appears here. A guest's disks never do.
func mountedPath(path []byte) (*fs.Volume, []byte) {
	i := 0
	for i < len(path) && path[i] != '/' {
		i++
	}
	device, rest := path[:i], path[min(i+1, len(path)):]
	if string(device) == "main" && volume.Mounted() {
		return &volume, rest
	}
	u := findUnit(guest.WholeDisk(device))
	if u != nil && !u.reserved && u.volume.Mounted() {
		return &u.volume, rest
	}
	return nil, nil
}

// mountName(0) is the boot disk. The other slots can be empty.
func mountName(i int) []byte {
	if i == 0 {
		if volume.Mounted() {
			return unsafe.Slice(unsafe.StringData("main"), 4)
		}
	} else if u := &units[i-1]; u.usable() && !u.reserved && u.volume.Mounted() {
		return u.name()
	}
	return nil
}

func listMounts() {
	for i := 0; i <= len(units); i++ {
		if name := mountName(i); name != nil {
			printBytes(name)
			printText("/\n")
		}
	}
}

// Require a canonical path here even if the client has checked it already.
// In particular no alternate spelling may expose a management credential.
func hostPath(name []byte) (*fs.Volume, []byte, uint64) {
	if len(name) < 6 || string(name[:5]) != "/mnt/" {
		return nil, nil, noEntry
	}
	d, path := mountedPath(name[5:])
	if d == nil {
		return nil, nil, noEntry
	}
	for i, ch := range path {
		if ch == '/' && (i == 0 || i == len(path)-1 || path[i-1] == '/') {
			return nil, nil, invalid
		}
	}
	if d == &volume && fs.ManagementFile(path) {
		return nil, nil, accessDenied
	}
	return d, path, 0
}

func (p *process) hostFiles(t *thread) uint64 {
	x := &t.x
	op := x[1]
	var file [fs.HostPath]byte
	n, err := p.userString(x[2], file[:])
	if err != 0 {
		return err
	}
	name := file[:n]
	if !p.admin && !p.config.Project.AllowsInput(name) {
		return accessDenied
	}
	if op == fs.HostStat || op == fs.HostList {
		const stride = uint64(unsafe.Sizeof(fs.HostEntry{}))
		b := p.user(x[4], x[5], vm.Write)
		if x[5] < stride || x[5]%stride != 0 || b == nil || x[4]&7 != 0 {
			return badAddress
		}
		list := unsafe.Slice((*fs.HostEntry)(unsafe.Pointer(&b[0])), x[5]/stride)
		return hostList(name, list, op == fs.HostStat)
	}
	d, path, err := hostPath(name)
	if err != 0 {
		return err
	}
	if len(path) == 0 {
		return accessDenied
	}
	if op == fs.HostRename {
		var target [fs.HostPath]byte
		n, err := p.userString(x[4], target[:])
		if err != 0 {
			return err
		}
		dest, to, err := hostPath(target[:n])
		if err != 0 {
			return err
		}
		if d != dest {
			return ^uint64(17)
		} // EXDEV
		if len(to) == 0 {
			return accessDenied
		}
		return fileError(d.Rename(path, to))
	}
	if x[5] > fs.HostPutLimit {
		return ^uint64(26)
	}
	mode := uint64(vm.Read)
	if op == fs.HostRead {
		mode = vm.Write
	}
	data := p.user(x[4], x[5], mode)
	if data == nil && x[5] != 0 {
		return badAddress
	}
	n, why := d.HostIO(op, path, x[3], data, fileTime())
	if why != fs.OK {
		return fileError(why)
	}
	return uint64(n)
}

func hostList(name []byte, list []fs.HostEntry, stat bool) uint64 {
	if string(name) == "/" || string(name) == "/mnt" {
		if stat || string(name) == "/" {
			list[0].Directory([]byte("mnt"))
			return 1
		}
		n := 0
		for i := 0; i <= len(units); i++ {
			if disk := mountName(i); disk != nil && n < len(list) {
				list[n].Directory(disk)
				n++
			}
		}
		return uint64(n)
	}
	d, path, err := hostPath(name)
	if err != 0 {
		return err
	}
	if stat {
		if len(path) == 0 {
			list[0].Directory(name[5:])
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
	for i := 1; i <= fs.MaxFiles && n < len(list); i++ {
		if f, ok := d.In(dir, i); ok && !(d == &volume && dir == 0 && fs.ManagementFile(f.Name)) {
			d.Describe(&list[n], f)
			n++
		}
	}
	return uint64(n)
}
