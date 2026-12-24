//go:build baremetal

package main

import "unsafe"

const (
	minAltStack   = 2048
	redZone       = 128
	frameSize     = 1024
	frameBias     = 8 // return address popped by RET before rt_sigreturn
	contextOffset = 8
	infoOffset    = contextOffset + 304
	maskWord      = 37
	syscallSize   = 2
)

func installRestorer(page uintptr) {
	*(*[9]byte)(unsafe.Pointer(page + trampoline)) = [9]byte{0x48, 0xc7, 0xc0, 15, 0, 0, 0, 0x0f, 5} // mov $15,%rax; syscall
}

// Map the syscall-oriented register slots to Linux x86_64 gregset order.
var greg = [...]int{4, 5, 3, 9, 10, 11, 12, 13, 0, 1, 14, 6, 2, 8, 7}

func (t *thread) saveContext(frame, uc []uint64, addr, restorer uint64) {
	frame[0] = restorer
	m := uc[5:]
	for i, slot := range greg {
		m[i] = t.x[slot]
	}
	m[15], m[16], m[17], m[18] = t.sp, t.pc, t.pstate, 0x1b<<48|0x23
	m[19], m[20], m[21], m[22] = t.code, t.esr, t.mask, t.far
	m[23] = (addr + frameSize - 512) &^ 63
	copy(raw(m[23], 512), t.fx()[:512])
	t.pstate &^= 0x400 // handlers start with DF clear
}

func (t *thread) restoreContext(uc []uint64) uint64 {
	m := uc[5:]
	for i, slot := range greg {
		t.x[slot] = m[i]
	}
	t.sp, t.pc = m[15], m[16]
	const userFlags = 0xcd5 // arithmetic flags and DF, never IOPL or IF
	t.pstate = t.pstate&^userFlags | m[17]&userFlags
	return t.x[8]
}

func (t *thread) faultSignal() (uint64, signalInfo) {
	switch t.esr {
	case 0:
		return 8, signalInfo{code: 1, value: t.pc} // FPE_INTDIV
	case 1, 3:
		return 5, signalInfo{code: 1, value: t.pc}
	case 6:
		return 4, signalInfo{code: 2, value: t.pc}
	case 14:
		return sigSegv, signalInfo{code: 1 + int32(t.code&1), value: t.far}
	case 17:
		return 7, signalInfo{code: 1, value: t.pc}
	}
	return sigSegv, signalInfo{code: 128}
}
