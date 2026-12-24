//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	minAltStack   = 2048
	redZone       = 128
	frameSize     = 1344 // rt_sigframe, padding and a 64-byte aligned XSAVE image
	frameBias     = 8    // return address popped by RET before rt_sigreturn
	contextOffset = 8
	infoOffset    = contextOffset + 304
	maskWord      = 37
	syscallSize   = 2
	xstateMagic   = 0x46505853
	xstateEnd     = 0x46505845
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
	fp := (addr + infoOffset + 128 + 63) &^ 63
	m[23] = fp
	fx := t.fx()
	copy(raw(fp, 512), fx[:512])
	if useAVX {
		uc[0] = 1 // UC_FP_XSTATE
		copy(raw(fp+512, 320), fx[512:])
		// Linux _fpx_sw_bytes and the trailing FP_XSTATE_MAGIC2.
		state := frame[(fp-addr)/8:]
		state[58], state[59], state[60] = 836<<32|xstateMagic, 7, 832
		state[104] = xstateEnd
	}
	t.pstate &^= 0x400 // handlers start with DF clear
}

func (p *process) restoreContext(t *thread, uc []uint64) (uint64, bool) {
	m := uc[5:]
	fp := m[23]
	if fp == 0 {
		clear(t.fx()[:])
		t.initFP()
	} else {
		src := p.words(fp, 512/8, vm.Read)
		if src == nil {
			return 0, false
		}
		// XRSTOR runs at ring zero. Copy just the user components,
		// never an unchecked MXCSR, feature mask or reserved header.
		fx := t.fx()
		image := (*fxImage)(unsafe.Pointer(fx))
		in := (*fxImage)(unsafe.Pointer(&src[0]))
		mxcsr := in.mxcsr
		if mxcsr&^0xffff != 0 {
			return 0, false
		}
		image.cw, image.sw, image.tags, image.op = in.cw, in.sw, in.tags, in.op&0x7ff
		image.ip, image.dp, image.mxcsr = in.ip, in.dp, mxcsr
		image.st, image.xmm = in.st, in.xmm
		if useAVX {
			fx[512] = 3 // legacy FXSAVE, no upper YMM state
			if src[58] == 836<<32|xstateMagic {
				ext := p.user(fp+512, 324, vm.Read)
				if ext == nil || *(*uint32)(unsafe.Pointer(&ext[320])) != xstateEnd {
					return 0, false
				}
				fx[512] = ext[0] & 7
				copy(fx[576:], ext[64:320])
			}
		}
	}
	for i, slot := range greg {
		t.x[slot] = m[i]
	}
	t.sp, t.pc = m[15], m[16]
	const userFlags = 0xcd5 // arithmetic flags and DF, never IOPL or IF
	t.pstate = t.pstate&^userFlags | m[17]&userFlags
	return t.x[8], true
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
