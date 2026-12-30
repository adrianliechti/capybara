//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The virtual directories never expose block volumes or the host's
// pseudo-files. A '/' grant adds ordinary root files and mount points.
const (
	mountDirID = fs.ShareRoot + 1
	uuidDirID  = mountDirID + 1
)

func (v *nfsService) directory(id uint32, e *fs.HostEntry) uint64 {
	*e = fs.HostEntry{Instance: id, Mode: fs.HostDir | fs.HostReadOnly | 0555, Change: v.change, Modified: v.modified}
	switch id {
	case mountDirID:
		copy(e.Name[:], "mnt")
	case uuidDirID:
		copy(e.Name[:], "by-uuid")
	}
	return 1
}

func (v *nfsService) virtual(th *thread, op uint64) uint64 {
	switch op {
	case fs.HostSpace:
		x := &th.x
		if x[5] != 40 || x[4]&7 != 0 {
			return invalid
		}
		words := v.worker.words(x[4], 5, vm.Write)
		if words == nil {
			return badAddress
		}
		clear(words)
		words[4] = fs.HostName
		return 40
	case fs.HostRead:
		return isDir
	}
	return readOnlyFS
}

func (s *fileShare) describe(name []byte, e *fs.HostEntry) uint64 {
	t, root, valid := s.mount()
	if !valid {
		return staleHandle
	}
	if n := s.stat(t, root, root, e); n != 1 {
		return n
	}
	clear(e.Name[:])
	copy(e.Name[:], name)
	return 1
}

// PUTROOTFH uses the virtual root as a selector. If the client has a
// whole-host grant it receives that grant's own revocable handle.
func (v *nfsService) top(th *thread, peer netstack.IP, root *fileShare, op uint64, name []byte, list []fs.HostEntry) uint64 {
	switch op {
	case fs.HostStat:
		if len(name) == 0 {
			if root != nil {
				return root.describe(nil, &list[0])
			}
			return v.directory(fs.ShareRoot, &list[0])
		}
		if root != nil && string(name) == "mnt" {
			return v.directory(mountDirID, &list[0])
		}
		if s := v.named(peer, name); s != nil && s != root {
			return s.describe(name, &list[0])
		}
		if root != nil {
			return root.files(th, peer, fs.ShareRoot, name, list)
		}
		return noEntry
	case fs.HostReadDir:
	default:
		return v.virtual(th, op)
	}

	skip, n := th.x[3], 0
	if root != nil {
		if skip > 0 {
			skip--
		} else {
			v.directory(mountDirID, &list[n])
			n++
		}
	}
	for _, s := range v.shares[:v.serial+1] {
		if n == len(list) {
			return uint64(n)
		}
		if s == nil || s == root || s.diskIndex != 0 || !s.allowed(peer) || root != nil && string(s.label[:s.length]) == "mnt" {
			continue
		}
		if r := s.describe(s.label[:s.length], &list[n]); r != 1 {
			if r == staleHandle {
				continue
			}
			return r
		}
		if skip > 0 {
			skip--
		} else {
			n++
		}
	}
	if root == nil || n == len(list) {
		return uint64(n)
	}
	t, _, valid := root.mount()
	if !valid {
		return staleHandle
	}
	m := root.readDir(peer, t, nil, skip, list[n:])
	if int64(m) < 0 {
		return m
	}
	return uint64(n) + m
}

func (v *nfsService) disks(th *thread, root *fileShare, id uint32, op uint64, name []byte, list []fs.HostEntry) uint64 {
	switch op {
	case fs.HostStat:
		switch string(name) {
		case "":
			return v.directory(id, &list[0])
		case "..":
			if id == mountDirID {
				return root.describe(nil, &list[0])
			}
			return v.directory(mountDirID, &list[0])
		}
	case fs.HostReadDir:
	default:
		return v.virtual(th, op)
	}
	skip, n := th.x[3], 0
	if id == mountDirID && (op == fs.HostReadDir || string(name) == "by-uuid") {
		if op == fs.HostReadDir && skip > 0 {
			skip--
		} else {
			v.directory(uuidDirID, &list[0])
			n++
			if op == fs.HostStat {
				return 1
			}
		}
	}
	// Skip the primary disk's UUID. It would be a second path to '/'.
	for i := 1; i < mountCount() && n < len(list); i++ {
		key := mountName(i, id == uuidDirID)
		if len(key) == 0 || op == fs.HostStat && string(key) != string(name) {
			continue
		}
		if op == fs.HostReadDir && skip > 0 {
			skip--
			continue
		}
		s := v.mounted(root, i)
		if s == nil {
			return tooManyFiles
		}
		if r := s.describe(key, &list[n]); r != 1 {
			return r
		}
		n++
		if op == fs.HostStat {
			return 1
		}
	}
	if op == fs.HostStat {
		return noEntry
	}
	return uint64(n)
}

// Use one handle space for a disk's label and UUID. After a remount the
// old hostRef fails and the replacement always gets a new tag.
func (v *nfsService) mounted(root *fileShare, index int) *fileShare {
	for i, s := range v.shares[:v.serial+1] {
		if s == nil || s.diskIndex != index {
			continue
		}
		if _, _, ok := s.mount(); ok {
			return s
		}
		v.shares[i] = nil
		s.release()
	}
	if v.serial+1 == len(v.shares) {
		return nil
	}
	s := (*fileShare)(kernelPages(1))
	if s == nil {
		return nil
	}
	s.network, s.mask = root.network, root.mask
	s.diskIndex, s.parent = index, mountDirID
	n := copy(s.name[:], guest.MountRoot)
	key := mountName(index, false)
	if uuid := mountName(index, true); len(uuid) != 0 {
		if len(key) == 0 {
			s.parent = uuidDirID
		}
		n += copy(s.name[n:], guest.ByUUID)
		key = uuid
	}
	s.n = n + copy(s.name[n:], key)
	s.bind(s.name[:s.n])
	v.insert(s)
	return s
}
