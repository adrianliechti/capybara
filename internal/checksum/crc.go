// Package checksum implements the block checksums shared by the native
// and external filesystems. The kernel owns all storage and has no init runner.
package checksum

const (
	IEEE       = 0xedb88320
	Castagnoli = 0x82f63b78
)

// CRC32 uses a reflected polynomial. Each mount prepares its own tables.
type CRC32 struct {
	table          [8][256]uint32
	power          [44]uint32 // powers of two bytes up to the WFS2 file limit
	poly           uint32
	vector         bool
	step16, step64 [2]uint64
}

func (t *CRC32) Init(poly uint32) {
	if t.poly == poly {
		return
	}
	t.poly, t.vector = poly, carryless
	for i := range 256 {
		r := uint32(i)
		for j := range t.table {
			for range 8 {
				r = r>>1 ^ (poly & -(r & 1))
			}
			t.table[j][i] = r
		}
	}
	// The high bit represents one in the reflected convention.
	factor := uint32(1 << (31 - 8))
	for i := range t.power {
		t.power[i] = factor
		factor = t.multiply(factor, factor)
	}
	if t.vector {
		t.step16 = t.factors(128)
		t.step64 = t.factors(512)
	}
}

// A 128-bit group has two reflected 64-bit halves, high-degree bits
// first. Folding by k bits multiplies them by x^(k+64) and x^k. A
// reflected 32-bit remainder times 64 bits occupies 95 of 128 bits,
// leaving an implicit advance of 33 bits in the product.
func (t *CRC32) factors(k int) [2]uint64 {
	var f [2]uint64
	r := uint32(1 << 31)
	for i := 1; i <= k+64-33; i++ {
		r = r>>1 ^ (t.poly & -(r & 1))
		if i == k-33 {
			f[1] = uint64(r)
		}
	}
	f[0] = uint64(r)
	return f
}

func u32(b []byte) uint32 {
	_ = b[3]
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func (t *CRC32) word(a, b uint32) uint32 {
	return t.table[7][byte(a)] ^ t.table[6][byte(a>>8)] ^ t.table[5][byte(a>>16)] ^ t.table[4][a>>24] ^
		t.table[3][byte(b)] ^ t.table[2][byte(b>>8)] ^ t.table[1][byte(b>>16)] ^ t.table[0][b>>24]
}

// Update continues a complemented CRC, as used by WFS2.
func (t *CRC32) Update(sum uint32, b []byte) uint32 { return ^t.Raw(^sum, b) }

// Raw continues an uncomplemented accumulator, as used by ext4.
func (t *CRC32) Raw(sum uint32, b []byte) uint32 {
	if t.vector && len(b) >= 128 {
		n := len(b) &^ 63
		sum = t.fold(sum, b[:n], nil)
		b = b[n:]
	}
	// Two independent streams let the CPU overlap the table lookups.
	// The second stream has a zero initial state so its contribution
	// combines by XOR after advancing the first over the same length.
	if len(b) >= 2048 {
		half := (len(b) / 2) &^ 7
		other := uint32(0)
		for i := 0; i < half; i += 8 {
			sum = t.word(sum^u32(b[i:]), u32(b[i+4:]))
			other = t.word(other^u32(b[half+i:]), u32(b[half+i+4:]))
		}
		sum = t.Advance(sum, uint64(half)) ^ other
		b = b[2*half:]
	}
	for len(b) >= 8 {
		sum = t.word(sum^u32(b), u32(b[4:]))
		b = b[8:]
	}
	for _, c := range b {
		sum = t.table[0][byte(sum)^c] ^ sum>>8
	}
	return sum
}

// For equal-length byte ranges the initial and final complements cancel.
// Accumulate the difference between the old and new content checksums
// while the original bytes are still available.
func (t *CRC32) Difference(sum uint32, old, data []byte) uint32 {
	if t.vector && len(data) >= 128 {
		n := len(data) &^ 63
		sum = t.fold(sum, old[:n], data[:n])
		old, data = old[n:], data[n:]
	}
	if len(data) >= 2048 {
		half := (len(data) / 2) &^ 7
		other := uint32(0)
		for i := 0; i < half; i += 8 {
			sum = t.word(sum^u32(old[i:])^u32(data[i:]), u32(old[i+4:])^u32(data[i+4:]))
			other = t.word(other^u32(old[half+i:])^u32(data[half+i:]), u32(old[half+i+4:])^u32(data[half+i+4:]))
		}
		sum = t.Advance(sum, uint64(half)) ^ other
		old, data = old[2*half:], data[2*half:]
	}
	for len(data) >= 8 {
		sum = t.word(sum^u32(old)^u32(data), u32(old[4:])^u32(data[4:]))
		old, data = old[8:], data[8:]
	}
	for i, c := range data {
		sum = t.table[0][byte(sum)^old[i]^c] ^ sum>>8
	}
	return sum
}

// Each unchanged suffix byte advances the checksum difference by eight
// bits. Apply whole powers of two so no suffix data needs to be read.
func (t *CRC32) Advance(sum uint32, suffix uint64) uint32 {
	for i := 0; suffix != 0 && sum != 0; i++ {
		if suffix&1 != 0 {
			sum = t.multiply(t.power[i], sum)
		}
		suffix >>= 1
	}
	return sum
}

func (t *CRC32) multiply(a, b uint32) uint32 {
	if carryless && t.vector {
		// The product of two reflected 32-bit remainders has its
		// constant term at bit 62. Bits 31..62 are already reduced.
		// Advance the low 31 by 32 bits with one leading zero.
		p := bitProduct(a, b)
		low := uint32(p << 1)
		return uint32(p>>31) ^ t.table[3][byte(low)] ^ t.table[2][byte(low>>8)] ^
			t.table[1][byte(low>>16)] ^ t.table[0][low>>24]
	}
	var product uint32
	for a != 0 {
		product ^= b & -(a >> 31)
		b = b>>1 ^ (t.poly & -(b & 1))
		a <<= 1
	}
	return product
}
