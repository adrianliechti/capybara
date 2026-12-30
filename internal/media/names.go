package media

import "github.com/adrianliechti/capybara/internal/fs"

// The shell, SFTP and on-disk ext4 names use bytes. Windows filesystems use
// little-endian UTF-16. Reject a malformed spelling rather than substituting
// a character that could name another file.
func decode(s []byte) (uint32, int) {
	if len(s) == 0 {
		return 0, 0
	}
	a := s[0]
	if a < 128 {
		return uint32(a), 1
	}
	if a < 0xc2 || a > 0xf4 {
		return 0, 0
	}
	n := 2
	if a >= 0xe0 {
		n++
	}
	if a >= 0xf0 {
		n++
	}
	if n > len(s) {
		return 0, 0
	}
	r := uint32(a & (127 >> uint(n)))
	for _, b := range s[1:n] {
		if b&0xc0 != 0x80 {
			return 0, 0
		}
		r = r<<6 | uint32(b&63)
	}
	if n == 3 && r < 0x800 || n == 4 && r < 0x10000 || r >= 0xd800 && r < 0xe000 || r > 0x10ffff {
		return 0, 0
	}
	return r, n
}

func validName(name []byte) bool {
	if len(name) == 0 || len(name) > fs.HostName || string(name) == "." || string(name) == ".." {
		return false
	}
	for len(name) > 0 {
		r, n := decode(name)
		if n == 0 || r < ' ' || r >= 0x7f && r <= 0x9f || r == '/' {
			return false
		}
		name = name[n:]
	}
	return true
}

// Also apply the Windows filename restrictions to new names on portable
// media. Existing Windows and POSIX names are looked up exactly as stored.
func (v *Volume) newName(name []byte) bool {
	if v.part.System == "ext4" || v.part.System == "APFS" {
		return true
	}
	for _, c := range name {
		switch c {
		case '"', '*', ':', '<', '>', '?', '\\', '|':
			return false
		}
	}
	if name[len(name)-1] == '.' || name[len(name)-1] == ' ' {
		return false
	}
	var base [4]byte
	n := 0
	for _, c := range name {
		if c == '.' {
			break
		}
		if n == len(base) {
			return true
		}
		if c >= 'a' && c <= 'z' {
			c -= 32
		}
		base[n] = c
		n++
	}
	switch string(base[:n]) {
	case "CON", "PRN", "AUX", "NUL":
		return false
	}
	return !(n == 4 && (string(base[:3]) == "LPT" || string(base[:3]) == "COM") && base[3] >= '1' && base[3] <= '9')
}

func utf16le(dst, s []byte) int {
	at := 0
	for len(s) > 0 {
		r, n := decode(s)
		if n == 0 || at+2 > len(dst) {
			return 0
		}
		if r >= 0x10000 {
			if at+4 > len(dst) {
				return 0
			}
			r -= 0x10000
			put16(dst[at:], uint16(0xd800+r/1024))
			at += 2
			r = 0xdc00 + r%1024
		}
		put16(dst[at:], uint16(r))
		at += 2
		s = s[n:]
	}
	return at
}

func utf8name(dst, s []byte) []byte {
	at := 0
	for len(s) >= 2 {
		r := uint32(u16(s))
		s = s[2:]
		switch {
		case r < 128 && at < len(dst):
			dst[at] = byte(r)
			at++
		case r >= 128 && r < 2048 && at+2 <= len(dst):
			dst[at], dst[at+1] = 0xc0|byte(r>>6), 0x80|byte(r&63)
			at += 2
		case r >= 0xd800 && r < 0xe000:
			if r >= 0xdc00 || len(s) < 2 || u16(s) < 0xdc00 || u16(s) >= 0xe000 || at+4 > len(dst) {
				return nil
			}
			r = 0x10000 + ((r - 0xd800) << 10) + uint32(u16(s)-0xdc00)
			s = s[2:]
			dst[at], dst[at+1] = 0xf0|byte(r>>18), 0x80|byte((r>>12)&63)
			dst[at+2], dst[at+3] = 0x80|byte((r>>6)&63), 0x80|byte(r&63)
			at += 4
		case r >= 2048 && at+3 <= len(dst):
			dst[at], dst[at+1], dst[at+2] = 0xe0|byte(r>>12), 0x80|byte((r>>6)&63), 0x80|byte(r&63)
			at += 3
		default:
			return nil
		}
	}
	if len(s) != 0 {
		return nil
	}
	return dst[:at]
}

// Use the filesystem's own up-case mapping, independent of the machine's
// language and of the Unicode version of the build tools.
func (v *Volume) equal(a, b []byte) bool {
	for len(a) > 0 && len(b) > 0 {
		x, n := decode(a)
		y, m := decode(b)
		if n == 0 || m == 0 || x != y && (x > 65535 || y > 65535 || v.upcase[x] != v.upcase[y]) {
			return false
		}
		a, b = a[n:], b[m:]
	}
	return len(a) == 0 && len(b) == 0
}

// PathHash indexes open descriptions. Equal names on this filesystem
// must land in the same bucket, including alternate UTF-8 spellings
// matched by the volume's own uppercase table. Confirm hits with SameName.
func (v *Volume) PathHash(path []byte) uint32 {
	var hash uint32
	for len(path) != 0 {
		ch, n := uint32(path[0]), 1
		switch v.part.System {
		case "NTFS", "exFAT":
			ch, n = decode(path)
			if n == 0 {
				return 0
			}
			if ch <= 65535 {
				ch = uint32(v.upcase[ch])
			}
		case "APFS":
			if v.ap.flags&1 != 0 && ch >= 'A' && ch <= 'Z' {
				ch += 'a' - 'A'
			}
		}
		hash = hash*16777619 ^ ch
		path = path[n:]
	}
	return hash
}

func hexSerial(out []byte, value uint64) {
	const digits = "0123456789ABCDEF"
	for i := len(out) - 1; i >= 0; i-- {
		if len(out) == 9 && i == 4 {
			out[i] = '-'
			continue
		}
		out[i] = digits[value&15]
		value >>= 4
	}
}

// Uppercasing can affect path resolution and must preserve the basic
// alphabet and punctuation even on a volume with a custom Unicode table.
func (v *Volume) safeUpcase() bool {
	for i := uint16(0); i < 128; i++ {
		want := i
		if i >= 'a' && i <= 'z' {
			want -= 32
		}
		if v.upcase[i] != want {
			return false
		}
	}
	return true
}
