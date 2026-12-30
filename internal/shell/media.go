package shell

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media"
)

// A file command can address either kind of mount. Keep the block-volume
// namespace, guest settings and credential checks on the native disk.
type mounted struct {
	native   *fs.Volume
	external *media.Volume
}

func (d mounted) missing() bool { return d.native == nil && d.external == nil }

func (s *Shell) at(path []byte) (mounted, []byte) {
	if s.Media != nil && (string(path) == "/mnt" || len(path) >= 5 && string(path[:5]) == "/mnt/") {
		if m, rest := s.Media(path); m != nil {
			return mounted{external: m}, rest
		}
		if s.Find == nil {
			return mounted{}, nil
		}
	}
	if s.Find != nil {
		d, rest := s.Find(path)
		if !s.protected(d, rest) {
			return mounted{native: d}, rest
		}
	} else if len(path) > 0 && path[0] == '/' {
		return mounted{native: s.FS}, path[1:]
	}
	return mounted{}, nil
}

func (s *Shell) now() uint64 {
	if s.Now != nil {
		return s.Now()
	}
	return 0
}

func (d mounted) directory(path []byte) fs.Result {
	if d.external != nil {
		var e fs.HostEntry
		if r := d.external.Stat(path, &e); r != fs.OK {
			return r
		}
		if e.Mode&fs.HostDir == 0 {
			return fs.NotDirectory
		}
		return fs.OK
	}
	_, r := d.native.Directory(path)
	return r
}

func (s *Shell) mediaList(v *media.Volume, path []byte) fs.Result {
	count, r := v.List(path, nil, s.entry)
	if r == fs.OK && count == 0 {
		s.text("(empty)\n")
	}
	if r != fs.NotDirectory {
		return r
	}
	var e fs.HostEntry
	if r := v.Stat(path, &e); r != fs.OK {
		return r
	}
	if e.Mode&fs.HostDir != 0 {
		return fs.Unsupported
	}
	s.entry(fs.Info{Name: entryName(&e), Size: e.Size})
	return fs.OK
}

func entryName(e *fs.HostEntry) []byte {
	n := 0
	for n < len(e.Name) && e.Name[n] != 0 {
		n++
	}
	return e.Name[:n]
}

func (s *Shell) mediaFile(v *media.Volume, cmd byte, path, data []byte) fs.Result {
	op := uint64(fs.HostPut)
	var e fs.HostEntry
	switch cmd {
	case 'c':
		if r := v.Stat(path, &e); r != fs.OK {
			return r
		}
		b, r := v.Read(path)
		if r == fs.OK {
			s.contents(b, e.Size)
		}
		return r
	case 'r':
		if r := v.Stat(path, &e); r != fs.OK {
			return r
		}
		op = fs.HostUnlink
		if e.Mode&fs.HostDir != 0 {
			op = fs.HostRmdir
		}
	case 't':
		if r := v.Stat(path, &e); r != fs.NotFound {
			return r
		}
		op = fs.HostCreate
	case 'm':
		op = fs.HostMkdir
	case 'a':
		op = fs.HostAppend
		if r := v.Stat(path, &e); r == fs.NotFound {
			op = fs.HostCreate
		} else if r != fs.OK {
			return r
		}
	}
	_, r := v.HostIO(op, path, 0, data, s.now())
	return r
}

func (s *Shell) contents(buf []byte, size uint64) {
	s.bytes(buf)
	if len(buf) == 0 || buf[len(buf)-1] != '\n' {
		s.Put('\n')
	}
	if size > uint64(len(buf)) {
		s.text("(the first 65536 of ")
		s.number(int(size))
		s.text(" bytes)\n")
	}
}

// Only paths use quotes. In particular the text after a write or append
// remains byte-for-byte the user's input, including additional spaces.
func pathWord(b []byte) ([]byte, []byte, bool) {
	b = trim(b)
	if len(b) == 0 || b[0] != '"' && b[0] != '\'' {
		first, rest := word(b)
		return first, rest, true
	}
	for i := 1; i < len(b); i++ {
		if b[i] != b[0] {
			continue
		}
		if i == 1 || i+1 < len(b) && b[i+1] != ' ' {
			break
		}
		return b[1:i], b[min(len(b), i+2):], true
	}
	return nil, nil, false
}
