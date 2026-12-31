//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	directFile     = 0x10000
	directoryOnly  = 0x4000
	noFollow       = 0x8000
	exceptionLabel = " ESR="
	addressLabel   = " FAR="
	extraLabel     = " LR="
	elfMachine     = vm.MachineARM64
	userMode       = "EL0"
	vdsoName       = "__kernel_clock_gettime"
	vdsoVersion    = "LINUX_2.6.39"
	vdsoHash       = 0x075fcb89 // ELF hash of vdsoVersion
	initialFlags   = 0x340
	epollSize      = 16
	statWords      = 16
	statDevice     = 4 // st_rdev
)

// Full AArch64 trap frame. See user_arm64.s.
type registers struct {
	x                   [31]uint64
	sp, pc, pstate, tls uint64
	fpcr, fpsr          uint64
	esr, far, irq       uint64
	v                   [32][2]uint64

	// Only the shadow MMU's frame has a scale, see setClock.
	clock, clockAt, clockScale, clocks uint64
}

// Keep the assembly's scalar and vector save areas in sync.
var _ [248]byte = [unsafe.Offsetof(registers{}.sp)]byte{}
var _ [320]byte = [unsafe.Offsetof(registers{}.v)]byte{}
var _ [832]byte = [unsafe.Offsetof(registers{}.clock)]byte{}

// swap32 reads this CPU's instruction support directly from g.
var _ [56]byte = [unsafe.Offsetof(processor{}.hasLSE)]byte{}

//go:noescape
func readFeatures(registers *vm.ARM64Features)

func hwcap() (uint64, uint64) {
	var features vm.ARM64Features
	readFeatures(&features)
	return features.HWCAP()
}

func (r *registers) result(value uint64)   { r.x[0] = value }
func (r *registers) second(value uint64)   { r.x[1] = value }
func (r *registers) syscallNumber() uint64 { return r.x[8] }
func (r *registers) trap() uint64 {
	switch r.esr >> 26 {
	case 0x15:
		return trapSyscall
	case 0x20:
		return vm.Exec
	case 0x24:
		r.far = uint64(int64(r.far<<8) >> 8) // without a tag (TCR_EL1.TBI0)
		if r.esr&(1<<6) != 0 {
			return vm.Write
		}
		return vm.Read
	}
	return 0
}
func (r *registers) pageAbort() bool {
	fsc := r.esr & 63
	return fsc >= 4 && fsc <= 15 && r.far>>48 == 0
}
func (r *registers) cloneTLS() {
	if r.x[0]&cloneSetTLS != 0 {
		r.tls = r.x[3]
	}
}
func (r *registers) childTID() uint64      { return r.x[4] }
func setStatMode(st []uint64, mode uint64) { st[2] = 1<<32 | mode }

func enter(state *registers)
func setTimer(deadline uint64)
func (r *registers) initFP()                 {}
func (p *process) archCall(t *thread) uint64 { return unsupported }

func (r *registers) exceptionDetail() uint64 { return r.x[30] }
