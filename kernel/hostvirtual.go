//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
)

// The host exposes the same small device and process files as native
// applications. These directories are synthetic and never shadow credentials
// or depend on the existence of a private application disk.
var hostDirectories = [...]string{
	"/bin", "/dev", "/etc", "/etc/ssl", "/etc/ssl/certs",
	"/etc/terminfo", "/etc/terminfo/c",
	"/proc", "/proc/self", procFD,
}

var mountFiles = [...]string{"/proc/mounts", "/proc/self/mounts", "/proc/self/mountinfo"}

func hostDirectory(path []byte) bool {
	for _, dir := range hostDirectories {
		if string(path) == dir {
			return true
		}
	}
	return false
}

func hostMountFile(path []byte) bool {
	for _, name := range mountFiles {
		if string(path) == name {
			return true
		}
	}
	return false
}

// Return the direct child component or nil for another directory.
func directChild(dir, path []byte) []byte {
	i := len(dir)
	if len(path) <= i || string(path[:i]) != string(dir) {
		return nil
	}
	if i != 1 {
		if path[i] != '/' {
			return nil
		}
		i++
	}
	for _, ch := range path[i:] {
		if ch == '/' {
			return nil
		}
	}
	return path[i:]
}

func (p *process) virtualList(dir []byte, n uint64) uint64 {
	list := p.host.list[:]
	for _, path := range hostDirectories {
		if name := directChild(dir, hostBytes(path)); len(name) != 0 {
			list[n].Directory(name)
			list[n].Mode = fs.HostDir | 0555
			n++
		}
	}
	if string(dir) == "/" {
		return n
	}
	if string(dir) == procFD {
		for i := range p.fds[:p.top] {
			if p.file(uint64(i)) != nil {
				list[n] = fs.HostEntry{}
				decimal(list[n].Name[:], uint64(i))
				n++
			}
		}
		return n
	}
	for i := range virtualFiles {
		path := p.virtualName(i)
		if name := directChild(dir, path); len(name) != 0 {
			f := description{id: i}
			if p.virtualFile(path, &f) {
				list[n] = fs.HostEntry{}
				copy(list[n].Name[:], name)
				n++
			}
		}
	}
	for _, path := range mountFiles {
		if name := directChild(dir, hostBytes(path)); len(name) != 0 {
			list[n] = fs.HostEntry{}
			copy(list[n].Name[:], name)
			n++
		}
	}
	return n
}

// Handle these lookups after resolving relative paths in the host namespace.
// Passing the original user path to the private mount would lose the host cwd.
func (p *process) hostVirtual(path []byte, n, c, d uint64) uint64 {
	if underFD(path) {
		var buf [fs.HostPath]byte
		fd, target := p.fdTarget(path, buf[:])
		if fd == nil {
			return noEntry
		}
		if len(target) == 0 {
			return staleHandle
		}
		switch n {
		case 78:
			return p.putLink(target, c, d)
		case 79, 291:
			if d&0x100 != 0 {
				return p.putStat(n, fileStat{ino: hostHash(path), mode: 0120700, device: 1, size: uint64(len(target))}.dated(volume.MountedAt()), c)
			}
			if hostFD(fd) {
				st, err := p.hostInfo(target)
				if err != 0 {
					return err
				}
				return p.putHostStat(n, target, st, c)
			}
			return p.putStat(n, p.statData(fd), c)
		case 56:
			if c&noFollow != 0 {
				return loop
			}
			if target[0] != '/' {
				return noOperation
			}
			if hostFD(fd) || hostBinary(target) != nil {
				return p.hostOpen(target, c, d)
			}
			if hostMountFile(target) {
				return p.hostMountTable(target, c)
			}
			return p.openAt(target, c, d)
		}
		return readOnlyFS
	}
	var f description
	if !p.virtual(path, &f) {
		return hostPass
	}
	if string(path) == "/proc/self/exe" {
		switch n {
		case 78:
			return p.putLink(p.programPath[:p.programLen], c, d)
		case 79, 291:
			if d&0x100 != 0 {
				return p.putStat(n, fileStat{ino: hostHash(path), mode: 0120777, device: 1, size: uint64(p.programLen)}.dated(volume.MountedAt()), c)
			}
		}
	}
	switch n {
	case 56:
		return p.openAt(path, c, d)
	case 48, 79, 291, 439:
		return p.attributeOp(&f, n, c)
	case 78:
		return invalid
	case 49:
		return notDir
	}
	return readOnlyFS
}
