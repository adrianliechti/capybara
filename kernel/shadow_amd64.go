//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Roomette's kw_x64_regs. The guest owns the selectors, segment caches,
// upper ZMM lanes and masks. Capybara uses fixed ring 3 selectors.
type guestFrame struct {
	gpr                                [16]uint64
	rip, flags, origAX, fsBase, gsBase uint64
	cs, ss, ds, es, fs, gs             uint16
	compat                             uint32
	segments                           [25]uint32
	mxcsr                              uint32
	xcr0                               uint64
	cw, sw, tw, op                     uint16
	ip, dp                             uint64
	st                                 [8][16]byte
	zmm                                [32][64]byte
	k                                  [8]uint64
	interruptShadow                    uint64
	_                                  [7]uint64
}

// Only the architectural arithmetic flags and the direction flag can be
// set from the guest. Interrupts stay enabled and I/O privilege stays zero.
const guestFlags = 0xcd5

func (f *guestFrame) load(r *registers) bool {
	if f.rip >= vm.Limit || f.fsBase >= vm.Limit || f.gsBase >= vm.Limit ||
		f.gpr[4] >= vm.Limit || f.compat != 0 || f.interruptShadow != 0 || f.flags&0x100 != 0 ||
		f.mxcsr&^uint32(0xffff) != 0 {
		return false
	}
	g, x := &f.gpr, &r.x
	x[8], x[7], x[2], x[6] = g[0], g[1], g[2], g[3]
	r.sp, x[14], x[1], x[0] = g[4], g[5], g[6], g[7]
	x[4], x[5], x[3], x[9] = g[8], g[9], g[10], g[11]
	copy(x[10:14], g[12:])
	r.pc, r.pstate, r.tls, r.gs = f.rip, f.flags&guestFlags|initialFlags, f.fsBase, f.gsBase

	// Construct the standard XSAVE layout in trusted memory. Never take
	// its component mask, reserved bytes or offsets from a caller.
	r.fp = [832]byte{}
	if useAVX {
		r.fp[512] = 7
	}
	image := (*fxImage)(unsafe.Pointer(&r.fp[0]))
	image.cw, image.sw, image.op = f.cw, f.sw, f.op&0x7ff
	image.ip, image.dp, image.mxcsr = f.ip, f.dp, f.mxcsr
	for i := range 8 {
		if f.tw>>(2*i)&3 != 3 {
			image.tags |= 1 << i
		}
		image.st[i] = f.st[(i+int(f.sw>>11))&7]
	}
	for i := range 16 {
		copy(image.xmm[i][:], f.zmm[i][:16])
		if useAVX {
			copy(image.ymm[i][:], f.zmm[i][16:32])
		}
	}
	return true
}

// Standard, non-compacted x87/SSE/AVX image (XCR0=7).
type fxImage struct {
	cw, sw      uint16
	tags        byte
	_           byte
	op          uint16
	ip, dp      uint64
	mxcsr, mask uint32
	st          [8][16]byte
	xmm         [16][16]byte
	_           [160]byte
	ymm         [16][16]byte
}

// Keep the external ABI and XSAVE layouts checked at compile time.
var _ [2624]byte = [unsafe.Sizeof(guestFrame{})]byte{}
var _ [832]byte = [unsafe.Sizeof(fxImage{})]byte{}
var _ [448]byte = [unsafe.Offsetof(guestFrame{}.zmm)]byte{}
var _ [576]byte = [unsafe.Offsetof(fxImage{}.ymm)]byte{}

func (f *guestFrame) save(r *registers) {
	g, x := &f.gpr, &r.x
	g[0], g[1], g[2], g[3] = x[8], x[7], x[2], x[6]
	g[4], g[5], g[6], g[7] = r.sp, x[14], x[1], x[0]
	g[8], g[9], g[10], g[11] = x[4], x[5], x[3], x[9]
	copy(g[12:], x[10:14])
	f.rip, f.flags = r.pc, r.pstate&guestFlags|initialFlags
	image := (*fxImage)(unsafe.Pointer(&r.fp[0]))
	f.cw, f.sw, f.op = image.cw, image.sw, image.op&0x7ff
	f.ip, f.dp, f.mxcsr = image.ip, image.dp, image.mxcsr
	f.tw = 0
	for i := range 8 {
		physical := (i + int(f.sw>>11)) & 7
		f.st[physical] = image.st[i]
		// Expand FXSAVE's one-bit occupancy to the full x87 tag word.
		tag := uint16(3)
		if image.tags&(1<<physical) != 0 {
			exp := *(*uint16)(unsafe.Pointer(&image.st[i][8])) & 0x7fff
			sig := *(*uint64)(unsafe.Pointer(&image.st[i][0]))
			switch {
			case exp == 0 && sig == 0:
				tag = 1
			case exp == 0 || exp == 0x7fff || sig>>63 == 0:
				tag = 2
			default:
				tag = 0
			}
		}
		f.tw |= tag << (2 * physical)
	}
	for i := range 16 {
		copy(f.zmm[i][:16], image.xmm[i][:])
		if useAVX {
			copy(f.zmm[i][16:32], image.ymm[i][:])
		}
	}
}

func syncGuestCode() {} // CR3 switches serialize instruction fetch.
func trapTSC(trap uint64)

// trapClock keeps the CPU's own counter from a guest, whose clock differs.
func (p *process) trapClock(trap bool) {
	if trap {
		trapTSC(1)
	} else {
		trapTSC(0)
	}
}
