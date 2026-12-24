//go:build baremetal

package main

import "unsafe"

const (
	minAltStack   = 5120
	redZone       = 0
	frameSize     = 128 + 176 + 288 + 4096
	frameBias     = 0
	contextOffset = 128
	infoOffset    = 0
	maskWord      = 5
	syscallSize   = 4
)

func installRestorer(page uintptr) {
	*(*[2]uint32)(unsafe.Pointer(page + trampoline)) = [2]uint32{0xd2801168, 0xd4000001} // mov x8, #139; svc #0
}

// Linux arm64 ucontext has a 128-byte sigset area and a 16-byte aligned
// sigcontext. The FPSIMD record is followed by a zero terminator.
func (t *thread) saveContext(frame, uc []uint64, addr, restorer uint64) {
	m := uc[22:]
	m[0] = t.far
	copy(m[1:32], t.x[:])
	m[32], m[33], m[34] = t.sp, t.pc, t.pstate
	m[36], m[37] = 528<<32|0x46508001, t.fpcr<<32|t.fpsr
	for i, v := range t.v {
		m[38+2*i], m[39+2*i] = v[0], v[1]
	}
	t.x[30] = restorer
}

func (p *process) restoreContext(t *thread, uc []uint64) (uint64, bool) {
	m := uc[22:]
	if m[36] != 528<<32|0x46508001 {
		return 0, false
	}
	t.fpcr, t.fpsr = m[37]>>32, uint64(uint32(m[37]))
	for i := range t.v {
		t.v[i][0], t.v[i][1] = m[38+2*i], m[39+2*i]
	}
	copy(t.x[:], m[1:32])
	t.sp, t.pc = m[32], m[33]
	const nzcv = 0xf0000000
	t.pstate = t.pstate&^nzcv | m[34]&nzcv
	return t.x[0], true
}

func (t *thread) faultSignal() (uint64, signalInfo) {
	switch t.esr >> 26 {
	case 0x20, 0x24: // instruction or data abort
		code := int32(1)
		if t.esr&63 >= 12 && t.esr&63 <= 15 {
			code = 2
		}
		if t.esr&63 == 0x21 {
			return 7, signalInfo{code: 1, value: t.far}
		}
		return sigSegv, signalInfo{code: code, value: t.far}
	case 0x22, 0x26: // alignment
		return 7, signalInfo{code: 1, value: t.pc}
	case 0x3c:
		return 5, signalInfo{code: 1, value: t.pc}
	}
	return 4, signalInfo{code: 1, value: t.pc}
}
