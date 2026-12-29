package wifi

import "math/bits"

// sha1 is for WPA2 only, which uses it in HMAC.
type sha1 struct {
	h    [5]uint32
	buf  [64]byte
	size int
}

func (s *sha1) reset() {
	s.h, s.size = [5]uint32{0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476, 0xc3d2e1f0}, 0
}

func (s *sha1) write(b []byte) {
	for len(b) != 0 {
		n := copy(s.buf[s.size%64:], b)
		b, s.size = b[n:], s.size+n
		if s.size%64 == 0 {
			s.block()
		}
	}
}

func (s *sha1) block() {
	var w [80]uint32
	for i := range 16 {
		b := s.buf[i*4:][:4]
		w[i] = uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	}
	for i := 16; i < 80; i++ {
		w[i] = bits.RotateLeft32(w[i-3]^w[i-8]^w[i-14]^w[i-16], 1)
	}
	a, b, c, d, e := s.h[0], s.h[1], s.h[2], s.h[3], s.h[4]
	for i, v := range w {
		var f uint32
		switch i / 20 {
		case 0:
			f = b&c | ^b&d
			f += 0x5a827999
		case 1:
			f = b ^ c ^ d
			f += 0x6ed9eba1
		case 2:
			f = b&c | b&d | c&d
			f += 0x8f1bbcdc
		default:
			f = b ^ c ^ d
			f += 0xca62c1d6
		}
		a, b, c, d, e = bits.RotateLeft32(a, 5)+f+e+v, a, bits.RotateLeft32(b, 30), c, d
	}
	s.h[0] += a
	s.h[1] += b
	s.h[2] += c
	s.h[3] += d
	s.h[4] += e
}

func (s *sha1) sum() (out [20]byte) {
	size := s.size
	var pad [72]byte
	pad[0] = 0x80
	n := 64 - (size+8)%64 // 1 to 64
	for i := range 8 {
		pad[n+7-i] = byte(uint64(size) * 8 >> (8 * i))
	}
	s.write(pad[:n+8])
	for i, v := range s.h {
		out[4*i], out[4*i+1], out[4*i+2], out[4*i+3] = byte(v>>24), byte(v>>16), byte(v>>8), byte(v)
	}
	return out
}

// hmac keeps the state after the key, since a password needs it 8192 times.
type hmac struct{ inner, outer sha1 }

func (h *hmac) init(key []byte) {
	var pad [64]byte
	if len(key) > len(pad) {
		var s sha1
		s.reset()
		s.write(key)
		sum := s.sum()
		copy(pad[:], sum[:])
	} else {
		copy(pad[:], key)
	}
	for i := range pad {
		pad[i] ^= 0x36
	}
	h.inner.reset()
	h.inner.write(pad[:])
	for i := range pad {
		pad[i] ^= 0x36 ^ 0x5c
	}
	h.outer.reset()
	h.outer.write(pad[:])
}

func (h *hmac) sum(a, b []byte) [20]byte {
	s := h.inner
	s.write(a)
	s.write(b)
	inner := s.sum()
	s = h.outer
	s.write(inner[:])
	return s.sum()
}

// Key is what a password and the name of a network give. It is all that is
// needed to join, so there is no reason to store the password.
type Key [32]byte

// NewKey takes 4096 rounds for each half. ok is false unless the password has
// 8 to 63 characters of ASCII.
func NewKey(password, ssid []byte) (key Key, ok bool) {
	if len(password) < 8 || len(password) > 63 || len(ssid) == 0 || len(ssid) > MaxName {
		return key, false
	}
	for _, c := range password {
		if c < ' ' || c > '~' {
			return key, false
		}
	}
	var h hmac
	h.init(password)
	for half := range 2 {
		index := [4]byte{3: byte(half + 1)}
		u := h.sum(ssid, index[:])
		t := u
		for range 4095 {
			u = h.sum(u[:], nil)
			for i := range t {
				t[i] ^= u[i]
			}
		}
		copy(key[20*half:], t[:])
	}
	return key, true
}
