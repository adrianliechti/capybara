//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// The kernel issues handles relative to one directory and one mount.
// CPU 0 serializes access with the console, Zsh and SFTP.
type fileShare struct {
	tag           uint32
	label         [fs.MaxLabel]byte
	length        int
	client        [18]byte
	clientLen     int
	network, mask netstack.IP
	diskIndex     int // a mount below the whole-host export, zero for explicit exports
	parent        uint32
	name          [fs.HostPath]byte
	n             int
	root          hostRef
	handles       fs.ShareHandles

	// External filesystems have path-based drivers. Track renames in the
	// same callback that updates the native shell's open descriptions.
	refs       [refBlocks]*shareRefs
	used, free uint32
}

var _ [pageSize - unsafe.Sizeof(fileShare{})]byte

func (s *fileShare) allowed(ip netstack.IP) bool { return ip&s.mask == s.network }

func (s *fileShare) whole() bool { return string(s.label[:s.length]) == "/" }

// Check the resolved disk and first component. In particular, a UUID
// alias, a guessed filehandle and a rename target have the same policy
// as a normal lookup. Host block volumes are never ordinary files.
func privatePath(d *fs.Volume, path []byte) bool {
	for i, c := range path {
		if c == '/' {
			path = path[:i]
			break
		}
	}
	return reservedHostPath(d, path) || fs.ManagementFile(path) || d == volume && (fs.AdminTree(path) || savedGuest(path) != nil)
}

func (s *fileShare) hidden(peer netstack.IP, d *fs.Volume, path []byte) bool {
	if privatePath(d, path) {
		return true
	}
	if !s.whole() {
		return false
	}
	for i, c := range path {
		if c == '/' {
			path = path[:i]
			break
		}
	}
	// A named export takes precedence over a real entry of the same
	// name only for a peer allowed to see the export.
	return export.named(peer, path) != nil
}

func (s *fileShare) prepare(name []byte) bool {
	t, rel, err := hostMountAt(name)
	if err != 0 || t.disk != nil && (privatePath(t.disk, rel) || t.disk == volume && len(rel) == 0 && !s.whole()) {
		commandError("Choose an ordinary directory or a mounted filesystem.\n")
		return false
	}
	if t.media != nil {
		var f fs.HostEntry
		if r := t.media.Stat(rel, &f); r != fs.OK {
			printError(r)
			return false
		}
		if f.Mode&fs.HostDir == 0 {
			printError(fs.NotDirectory)
			return false
		}
	} else if _, r := t.disk.Directory(rel); r != fs.OK {
		printError(r)
		return false
	}
	s.n = copy(s.name[:], name)
	s.bind(name)
	if s.root.instance == 0 {
		commandError("No mounted filesystem.\n")
		return false
	}
	return true
}

func (s *fileShare) mount() (hostMount, []byte, bool) {
	name := s.root.get()
	if len(name) == 0 || string(name) != string(s.name[:s.n]) {
		return hostMount{}, nil, false
	}
	t, rel, err := hostMountAt(name)
	return t, rel, err == 0 && t.disk == s.root.disk
}

func (s *fileShare) bind(name []byte) {
	s.root.set(name)
	if s.root.disk != nil {
		s.handles = s.root.disk.ShareHandles()
	}
}

// Only handles beneath the original export can be used, including after
// a local rename. A name argument is one component, checked here even
// when the server has already validated it. LOOKUPP stops at the root.
func (s *fileShare) resolve(peer netstack.IP, t hostMount, root []byte, id uint32, name []byte, dst []byte) ([]byte, uint64) {
	path := root
	if id != fs.ShareRoot {
		if id == 0 {
			return nil, staleHandle
		}
		if t.media != nil {
			i := (id - 2) % refLimit
			if i >= s.used {
				return nil, staleHandle
			}
			r := s.ref(i)
			if r.id != id || r.n == 0 {
				return nil, staleHandle
			}
			path = r.data[:r.n]
		} else {
			number := s.handles.Number(t.disk, id)
			if number == 0 {
				return nil, staleHandle
			}
			p, r := t.disk.Path(number, dst)
			if r != fs.OK {
				return nil, staleHandle
			}
			path = p[1:]
		}
		if len(root) > 0 && (len(path) <= len(root) || path[len(root)] != '/' || string(path[:len(root)]) != string(root)) {
			return nil, staleHandle
		}
	}
	if string(name) == ".." {
		if id == fs.ShareRoot {
			return nil, noEntry
		}
		i := len(path)
		for i > 0 && path[i-1] != '/' {
			i--
		}
		path, name = path[:max(i-1, 0)], nil
	}
	n := copy(dst, path)
	if len(name) != 0 {
		if string(name) == "." {
			return nil, invalid
		}
		for _, ch := range name {
			if ch == '/' || ch == 0 {
				return nil, invalid
			}
		}
		if n+1+len(name) >= len(dst) {
			return nil, longName
		}
		if n > 0 {
			dst[n] = '/'
			n++
		}
		n += copy(dst[n:], name)
	}
	if t.disk != nil && s.hidden(peer, t.disk, dst[:n]) {
		return nil, accessDenied
	}
	return dst[:n], 0
}

func (s *fileShare) entry(e *fs.HostEntry, ro bool) {
	e.Instance |= s.tag
	if ro {
		e.Mode = e.Mode&^0222 | fs.HostReadOnly
	}
}

func (s *fileShare) files(th *thread, peer netstack.IP, id uint32, name []byte, list []fs.HostEntry) uint64 {
	x := &th.x
	op := uint64(uint32(x[1]))
	p := export.worker
	t, root, valid := s.mount()
	if !valid {
		return staleHandle
	}
	if op != fs.HostStat && string(name) == ".." {
		return accessDenied
	}
	var buf [fs.HostPath]byte
	path, err := s.resolve(peer, t, root, id, name, buf[:])
	if err != 0 {
		// Hide private entries on lookup. For mutations, ENOENT on a
		// protected destination would invalidate the client's source.
		if op == fs.HostStat && err == accessDenied {
			return noEntry
		}
		return err
	}
	switch op {
	case fs.HostStat, fs.HostReadDir:
		if op == fs.HostStat {
			return s.stat(t, root, path, &list[0])
		}
		return s.readDir(peer, t, path, x[3], list)
	case fs.HostRead, fs.HostSpace:
	default:
		if t.readOnly() {
			return readOnlyFS
		}
		if len(path) <= len(root) {
			return accessDenied
		}
	}
	switch op {
	case fs.HostReplace, fs.HostCreate, fs.HostMkdir, fs.HostUnlink, fs.HostRmdir:
		if len(name) == 0 {
			return invalid
		}
	case fs.HostRead, fs.HostSpace, fs.HostWrite, fs.HostResize, fs.HostAttrs:
		if len(name) != 0 {
			return invalid
		}
	default:
		return unsupported
	}
	if op == fs.HostCreate || op == fs.HostMkdir {
		return fileError(t.create(path, op == fs.HostMkdir, x[3]&0777))
	}
	if op == fs.HostReplace {
		var component [fs.HostName + 1]byte
		k, why := p.userString(x[4], component[:])
		if why != 0 {
			return why
		}
		if k == 0 || string(component[:k]) == ".." || x[3] > 1<<32-1 {
			return invalid
		}
		if uint32(x[3])&^fs.ShareMask != s.tag {
			return ^uint64(17) // EXDEV
		}
		var target [fs.HostPath]byte
		dest, why := s.resolve(peer, t, root, uint32(x[3])&fs.ShareMask, component[:k], target[:])
		if why != 0 {
			return why
		}
		return t.rename(path, t, dest, true)
	}
	data, why := p.hostBuffer(op, x[4], x[5])
	if why != 0 {
		return why
	}
	count, r := t.io(path, op, x[3], data)
	if r != fs.OK {
		return fileError(r)
	}
	return uint64(count)
}

func (s *fileShare) stat(t hostMount, root, path []byte, e *fs.HostEntry) uint64 {
	if m := t.media; m != nil {
		if r := m.Stat(path, e); r != fs.OK {
			return fileError(r)
		}
		e.Change = m.Changes()
		if len(path) != len(root) {
			e.Instance = s.remember(m, path)
		}
	} else if len(path) == 0 {
		e.Directory(nil)
		e.Modified = export.modified
		e.Change = uint32(t.disk.Revision()) + export.change
	} else {
		f, r := t.disk.Stat(path)
		if r != fs.OK {
			return fileError(r)
		}
		t.disk.Describe(e, f)
		e.Change = uint32(t.disk.Revision())
		e.Instance = s.handles.Handle(t.disk, f.Number)
	}
	if len(path) == len(root) {
		e.Instance = fs.ShareRoot
	}
	if e.Instance == 0 {
		return tooManyFiles
	}
	s.entry(e, t.readOnly())
	return 1
}

func (s *fileShare) readDir(peer netstack.IP, t hostMount, path []byte, skip uint64, list []fs.HostEntry) uint64 {
	if m := t.media; m != nil {
		n, r := m.ReadDir(path, skip, list, nil)
		if r != fs.OK {
			return fileError(r)
		}
		var buf [fs.HostPath]byte
		at := copy(buf[:], path)
		if at > 0 {
			buf[at] = '/'
			at++
		}
		for i := range n {
			e := &list[i]
			end := 0
			for end < len(e.Name) && e.Name[end] != 0 {
				end++
			}
			if at+end >= len(buf) {
				return longName
			}
			copy(buf[at:], e.Name[:end])
			e.Change = m.Changes()
			e.Instance = s.remember(m, buf[:at+end])
			if e.Instance == 0 {
				return tooManyFiles
			}
			s.entry(e, m.ReadOnly())
		}
		return uint64(n)
	}
	dir, r := t.disk.Directory(path)
	if r != fs.OK {
		return fileError(r)
	}
	n := 0
	for i := 1; i <= fs.MaxFiles && n < len(list); i++ {
		f, ok := t.disk.In(dir, i)
		if !ok || dir == 0 && s.hidden(peer, t.disk, f.Name) {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		t.disk.Describe(&list[n], f)
		list[n].Instance = s.handles.Handle(t.disk, i)
		if list[n].Instance == 0 {
			return tooManyFiles
		}
		list[n].Change = uint32(t.disk.Revision())
		s.entry(&list[n], t.disk.ReadOnly())
		n++
	}
	return uint64(n)
}
