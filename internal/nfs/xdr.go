package nfs

import "encoding/binary"

// All variable length fields, including arrays, are bounded before use.
// A short record poisons the decoder. An operation checks bad before
// changing the filesystem or any client state.
type decoder struct {
	b   []byte
	bad bool
}

func (d *decoder) take(n uint32) []byte {
	if d.bad || uint64(n) > uint64(len(d.b)) {
		d.bad = true
		return nil
	}
	b := d.b[:n]
	d.b = d.b[n:]
	return b
}

func (d *decoder) uint() uint32 {
	if b := d.take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (d *decoder) hyper() uint64 {
	if b := d.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

func (d *decoder) boolean() bool {
	v := d.uint()
	if v > 1 {
		d.bad = true
	}
	return v == 1
}

func (d *decoder) count(limit uint32) uint32 {
	n := d.uint()
	if n > limit {
		d.bad = true
		return 0
	}
	return n
}

func (d *decoder) opaque(limit uint32) []byte {
	n := d.count(limit)
	p := d.take(n)
	for _, v := range d.take(-n & 3) {
		if v != 0 {
			d.bad = true
		}
	}
	return p
}

func (d *decoder) done() bool { return !d.bad && len(d.b) == 0 }

type encoder []byte

func (e *encoder) uint(v uint32)  { *e = binary.BigEndian.AppendUint32(*e, v) }
func (e *encoder) hyper(v uint64) { *e = binary.BigEndian.AppendUint64(*e, v) }

func (e *encoder) boolean(v bool) {
	if v {
		e.uint(1)
	} else {
		e.uint(0)
	}
}

func (e *encoder) opaque(b []byte) {
	e.uint(uint32(len(b)))
	*e = append(*e, b...)
	*e = append(*e, make([]byte, -len(b)&3)...)
}

func (e *encoder) reserve() int {
	at := len(*e)
	e.uint(0)
	return at
}

func (e encoder) set(at int, v uint32) {
	binary.BigEndian.PutUint32(e[at:], v)
}

// NFSv4.2 defines attributes in the first three words. Unknown high
// bits are ignored in GETATTR and rejected when applying attributes.
type bitmap [3]uint32

func (d *decoder) bitmap() (bitmap, bool) {
	var m bitmap
	extra := false
	for i := range d.count(64) {
		v := d.uint()
		if i < uint32(len(m)) {
			m[i] = v
		} else if v != 0 {
			extra = true
		}
	}
	return m, extra
}

func (e *encoder) bitmap(m bitmap) {
	n := len(m)
	for n > 0 && m[n-1] == 0 {
		n--
	}
	e.uint(uint32(n))
	for _, v := range m[:n] {
		e.uint(v)
	}
}

func bits(nums ...int) bitmap {
	var m bitmap
	for _, n := range nums {
		m[n/32] |= 1 << (n % 32)
	}
	return m
}

func (m bitmap) has(n int) bool { return m[n/32]&(1<<(n%32)) != 0 }

func (m bitmap) intersect(other bitmap) bitmap {
	for i := range m {
		m[i] &= other[i]
	}
	return m
}
