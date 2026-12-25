package shell

import "github.com/adrianliechti/capybara/internal/fs"

const Home = "/mnt/main"

// Resolve resolves a shell path without needing a Go heap in the kernel.
// Dot and dot-dot are handled here, before looking up a mount. In particular
// a missing removable disk must never turn a relative write into a main-disk
// write.
func Resolve(cwd, name, dst []byte) []byte {
	n := 0
	if len(name) == 0 || name[0] != '/' {
		if len(cwd) > len(dst) {
			return nil
		}
		n = copy(dst, cwd)
	}
	for len(name) > 0 {
		i := 0
		for i < len(name) && name[i] != '/' {
			i++
		}
		part := name[:i]
		name = name[min(i+1, len(name)):]
		switch string(part) {
		case "", ".":
		case "..":
			for n > 0 && dst[n-1] != '/' {
				n--
			}
			if n > 0 {
				n--
			}
		default:
			if len(part) > fs.MaxName {
				return nil
			}
			for _, ch := range part {
				if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '-' || ch == '_') {
					return nil
				}
			}
			if n == 1 && dst[0] == '/' {
				n = 0
			}
			if n+len(part)+1 >= len(dst) {
				return nil
			}
			dst[n] = '/'
			n++
			n += copy(dst[n:], part)
		}
	}
	if n == 0 {
		dst[0] = '/'
		n++
	}
	return dst[:n]
}

// Directory belongs to a single terminal. Remote calls pass it explicitly
// so concurrent consoles and the management service can share a shell.
func (s *Shell) Directory() []byte {
	if s.cwdLen == 0 {
		s.cwdLen = copy(s.cwd[:], Home)
	}
	return s.cwd[:s.cwdLen]
}

func (s *Shell) SetDirectory(name []byte) bool {
	if len(name) == 0 {
		s.cwdLen = 0
		return true
	}
	if name[0] != '/' {
		return false
	}
	resolved := Resolve(nil, name, s.paths[0][:])
	if resolved == nil || string(resolved) != string(name) {
		return false
	}
	s.cwdLen = copy(s.cwd[:], resolved)
	return true
}

func (s *Shell) cd(name []byte) fs.Result {
	if len(name) == 0 {
		s.cwdLen = 0
		return fs.OK
	}
	switch string(name) {
	case "/", "/mnt", "/mnt/by-uuid":
	default:
		d, path := s.at(name)
		if d == nil {
			return fs.NoVolume
		}
		if _, err := d.Directory(path); err != fs.OK {
			return err
		}
	}
	s.cwdLen = copy(s.cwd[:], name)
	return fs.OK
}
