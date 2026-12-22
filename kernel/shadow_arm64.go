//go:build baremetal

package main

import "unsafe"

// First 800 bytes of Roomette's kw_regs. Predicate registers after this
// prefix stay in Roomette. Never load an untrusted SPSR or EL1 stack.
type guestFrame struct {
	x                        [31]uint64
	sp, pc                   uint64
	nzcv, fpcr, fpsr, pstate uint32
	tls                      uint64
	v                        [32][2]uint64
}

var _ [800]byte = [unsafe.Sizeof(guestFrame{})]byte{}
var _ [288]byte = [unsafe.Offsetof(guestFrame{}.v)]byte{}

func guestCounterAccess(bits uint64)
func syncGuestCode()
func (f *guestFrame) load(r *registers) bool {
	r.x, r.sp, r.pc, r.tls, r.v = f.x, f.sp, f.pc, f.tls, f.v
	r.pstate = uint64(f.nzcv&0xf0000000) | initialFlags
	r.fpcr, r.fpsr = uint64(f.fpcr), uint64(f.fpsr)
	return true
}
func (f *guestFrame) save(r *registers) {
	f.x, f.sp, f.pc, f.tls, f.v = r.x, r.sp, r.pc, r.tls, r.v
	f.nzcv, f.fpcr, f.fpsr = uint32(r.pstate)&0xf0000000, uint32(r.fpcr), uint32(r.fpsr)
}

func (p *process) beginSlice() {
	armTimer(min(counter()+p.hz/1000, p.nextTimer))
	guestCounterAccess(0)
}
func (p *process) endSlice(event uint64) {
	guestCounterAccess(2)
	if event != shadowTick {
		armTimer(p.nextTimer)
	}
}
