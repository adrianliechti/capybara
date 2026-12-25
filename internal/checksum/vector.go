//go:build goexperiment.simd && go1.27 && (arm64 || amd64)

package checksum

import "simd/archsimd"

var wide, carryless bool

// Configure runs once at startup, before any volume is mounted. The
// kernel discovers CPU capabilities itself, before enabling the fast path.
func Configure(vectors, hasMultiply bool) { wide, carryless = vectors, vectors && hasMultiply }

func load(b []byte) archsimd.Uint64x2 {
	return archsimd.LoadUint8x16(b).ReshapeToUint64s()
}

func shift(x, k archsimd.Uint64x2) archsimd.Uint64x2 {
	return x.CarrylessMultiplyEven(k).Xor(x.CarrylessMultiplyOdd(k))
}

func bitProduct(a, b uint32) uint64 {
	var x, y archsimd.Uint64x2
	x, y = x.SetElem(0, uint64(a)), y.SetElem(0, uint64(b))
	return x.CarrylessMultiplyEven(y).GetElem(0)
}

// fold reduces a multiple of 64 bytes to a 16-byte group with the
// same CRC. Fold four independent groups in parallel and then join
// them in file order. For a range change, XOR the original and new
// contents in the registers without writing a temporary buffer.
func (t *CRC32) fold(seed uint32, b, delta []byte) uint32 {
	k := archsimd.LoadUint64x2Array(&t.step64)
	var a archsimd.Uint64x2
	a = a.SetElem(0, uint64(seed)).Xor(load(b))
	c, d, e := load(b[16:]), load(b[32:]), load(b[48:])
	if delta != nil {
		a, c = a.Xor(load(delta)), c.Xor(load(delta[16:]))
		d, e = d.Xor(load(delta[32:])), e.Xor(load(delta[48:]))
	}
	for i := 64; i < len(b); i += 64 {
		x := b[i : i+64]
		a = shift(a, k).Xor(load(x))
		c = shift(c, k).Xor(load(x[16:]))
		d = shift(d, k).Xor(load(x[32:]))
		e = shift(e, k).Xor(load(x[48:]))
		if delta != nil {
			y := delta[i : i+64]
			a, c = a.Xor(load(y)), c.Xor(load(y[16:]))
			d, e = d.Xor(load(y[32:])), e.Xor(load(y[48:]))
		}
	}
	k = archsimd.LoadUint64x2Array(&t.step16)
	a = shift(a, k).Xor(c)
	a = shift(a, k).Xor(d)
	a = shift(a, k).Xor(e)
	lo, hi := a.GetElem(0), a.GetElem(1)
	r := t.word(uint32(lo), uint32(lo>>32))
	return t.word(r^uint32(hi), uint32(hi>>32))
}

var wordMask = [2]uint64{0xffffffff, 0xffffffff}

// Accumulate eight independent lanes. Each word contributes to
// eight partial sums per complete group. Correct the weight for its
// position just once at the end, keeping all sums in 64 bits.
func fletcherVectors(b []byte) (uint64, uint64) {
	mask := archsimd.LoadUint64x2Array(&wordMask)
	var a, c, d, e, w, x, y, z archsimd.Uint64x2
	for len(b) >= 32 {
		lo, hi := load(b), load(b[16:])
		a = a.Add(lo.And(mask))
		c = c.Add(lo.ShiftAllRight(32))
		d = d.Add(hi.And(mask))
		e = e.Add(hi.ShiftAllRight(32))
		w, x, y, z = w.Add(a), x.Add(c), y.Add(d), z.Add(e)
		b = b[32:]
	}
	first, second := a.Add(c), d.Add(e)
	sum, weighted := first.Add(second), w.Add(x).Add(y.Add(z))
	even, odd := a.Add(d), c.Add(e)
	adjust := odd.GetElem(0) + 2*even.GetElem(1) + 3*odd.GetElem(1)
	adjust += 4 * (second.GetElem(0) + second.GetElem(1))
	return sum.GetElem(0) + sum.GetElem(1), 8*(weighted.GetElem(0)+weighted.GetElem(1)) - adjust
}

// Test complete 64-byte groups with one comparison. Use AND for full
// allocation bytes and OR for unused areas.
func uniformBlocks(b []byte, full bool) int {
	n := 0
	for len(b) >= 64 {
		a, c, d, e := load(b), load(b[16:]), load(b[32:]), load(b[48:])
		if full {
			x := a.And(c).And(d.And(e))
			if x.GetElem(0)&x.GetElem(1) != ^uint64(0) {
				break
			}
		} else {
			x := a.Or(c).Or(d.Or(e))
			if x.GetElem(0)|x.GetElem(1) != 0 {
				break
			}
		}
		n += 64
		b = b[64:]
	}
	return n
}

var halfMask = [4]uint32{0xffff, 0xffff, 0xffff, 0xffff}

// NetworkSum returns the one's-complement sum of a whole-vector prefix
// of a packet, and the number of bytes consumed. Keep the per-lane
// additions in 32 bits. A maximum-size IPv4 packet fits even after
// combining all lanes. Swap the folded sum once for network byte order.
func NetworkSum(b []byte) (uint32, int) {
	if !wide || len(b) > 65535 {
		return 0, 0
	}
	k := archsimd.LoadUint32x4Array(&halfMask)
	var sum archsimd.Uint32x4
	n := len(b) &^ 15
	for len(b) >= 16 {
		x := archsimd.LoadUint8x16(b).ReshapeToUint32s()
		sum = sum.Add(x.And(k).Add(x.ShiftAllRight(16)))
		b = b[16:]
	}
	s := sum.GetElem(0) + sum.GetElem(1) + sum.GetElem(2) + sum.GetElem(3)
	s = s>>16 + s&0xffff
	s = s>>16 + s&0xffff
	return (s&0xff)<<8 | s>>8, n
}
