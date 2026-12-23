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
func cleanData(addr, line uintptr)
func cacheType() uint64
func (f *guestFrame) load(r *registers) bool {
	r.x = f.x
	r.v = f.v
	r.sp, r.pc, r.tls = f.sp, f.pc, f.tls
	r.pstate = uint64(f.nzcv&0xf0000000) | initialFlags
	r.fpcr, r.fpsr = uint64(f.fpcr), uint64(f.fpsr)
	return true
}
func (f *guestFrame) save(r *registers) {
	f.x = r.x
	f.v = r.v
	f.sp, f.pc, f.tls = r.sp, r.pc, r.tls
	f.nzcv, f.fpcr, f.fpsr = uint32(r.pstate)&0xf0000000, uint32(r.fpcr), uint32(r.fpsr)
}

// trapClock keeps the CPU's own counter from a guest, whose clock differs.
func (p *process) trapClock(trap bool) {
	if trap {
		guestCounterAccess(0)
	} else {
		guestCounterAccess(2)
	}
}

// cleanCode writes a page back to where instruction fetches see it, if
// they do not see the data cache anyway (CTR_EL0.IDC). The VMM fills code
// pages with ordinary stores.
func cleanCode(page uintptr) {
	if ctr := cacheType(); ctr>>28&1 == 0 {
		cleanData(page, 4<<(ctr>>16&15))
	}
}

// readClock emulates MRS of CNTVCT_EL0 and CNTFRQ_EL0, which count
// nanoseconds for Linux programs.
func (p *process) readClock(slot int, r *registers) bool {
	const (
		system  = 0x18
		counter = 3<<20 | 2<<17 | 3<<14 | 14<<10 | 1
		hertz   = 3<<20 | 0<<17 | 3<<14 | 14<<10 | 1
	)
	if r.esr>>26 != system {
		return false
	}
	var value uint64
	switch r.esr & (1<<22 - 1) &^ (31 << 5) {
	case counter:
		value = p.guestClock()
	case hertz:
		value = 1e9
	default:
		return false
	}
	if reg := r.esr >> 5 & 31; reg < 31 {
		r.x[reg] = value
	}
	r.pc += 4
	return true
}
