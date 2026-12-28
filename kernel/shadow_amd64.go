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
	mxcsr := f.mxcsr // another thread can change the frame meanwhile
	if f.rip >= vm.Limit || f.fsBase >= vm.Limit || f.gsBase >= vm.Limit ||
		f.gpr[4] >= vm.Limit || f.compat != 0 || f.interruptShadow != 0 || f.flags&0x100 != 0 ||
		mxcsr&^uint32(0xffff) != 0 {
		return false
	}
	g, x := &f.gpr, &r.x
	x[8], x[7], x[2], x[6] = g[0], g[1], g[2], g[3]
	r.sp, x[14], x[1], x[0] = g[4], g[5], g[6], g[7]
	x[4], x[5], x[3], x[9] = g[8], g[9], g[10], g[11]
	copy(x[10:14], g[12:])
	r.pc, r.pstate, r.tls, r.gs = f.rip, f.flags&guestFlags|initialFlags, f.fsBase, f.gsBase

	// Build the standard XSAVE layout in trusted memory, and never take its
	// header from a caller. XSAVE clears the bit of a component that was in
	// its initial state, and XRSTOR then ignores what the image has of it. So
	// after the last program every component has to count again.
	fx := r.fx()
	image := (*fxImage)(unsafe.Pointer(fx))
	if useAVX {
		fx[512] = 7
	}
	image.cw, image.sw, image.op = f.cw, f.sw, f.op&0x7ff
	image.ip, image.dp, image.mxcsr = f.ip, f.dp, mxcsr
	image.tags = 0
	if f.tw == 0xffff && f.sw>>11&7 == 0 {
		image.st = f.st // no x87 code ran, the usual case
	} else {
		for i := range 8 {
			if f.tw>>(2*i)&3 != 3 {
				image.tags |= 1 << i
			}
			image.st[i] = f.st[(i+int(f.sw>>11))&7]
		}
	}
	loadVectors(fx, &f.zmm)
	return true
}

func loadVectors(image *[832]byte, zmm *[32][64]byte)
func saveVectors(image *[832]byte, zmm *[32][64]byte)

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
	f.fsBase, f.gsBase = r.tls, r.gs
	fx := r.fx()
	saveVectors(fx, &f.zmm)
	image := (*fxImage)(unsafe.Pointer(fx))
	f.cw, f.sw, f.op = image.cw, image.sw, image.op&0x7ff
	f.ip, f.dp, f.mxcsr = image.ip, image.dp, image.mxcsr
	if image.tags == 0 && f.sw>>11&7 == 0 {
		f.st, f.tw = image.st, 0xffff
		return
	}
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
}

func cleanCode(page uintptr) {}
func syncGuestCode()         {} // CR3 switches serialize instruction fetch.

// trapCounter keeps the CPU's own counter from a Linux application, whose
// clock differs, unless Roomette makes the time of it (shadowCounter).
func trapCounter(trap bool)

const canShareCounter = true

// enterShadow switches to a Linux application's tables.
func enterShadow(root uintptr) {
	hideCPUID()
	switchAddressSpace(root)
}

func leaveShadow(root uintptr) { switchAddressSpace(root) }

// setClock has the exception handler answer the application's reads of the
// counter without a way through Go, with the arithmetic of guestClock. What it
// leaves comes to readSystem, such as one at the end of a page.
func (r *registers) setClock(now, at uint64) {
	r.clock, r.clockAt, r.clockScale, r.clocks = now, at, system.scale, 0
}

// takeClocks returns how many reads the handler answered.
func (r *registers) takeClocks() uint64 { return r.clocks }

// readSystem emulates RDTSC and RDTSCP, which count nanoseconds for Linux
// programs. CR4.TSD turns them into a general protection fault.
func (p *process) readSystem(slot int, r *registers) bool {
	var code [3]byte
	if r.esr != 13 || r.code != 0 || !p.guestCode(slot, r.pc, code[:2]) || code[0] != 0x0f {
		return false
	}
	switch code[1] {
	case 0x31:
		r.pc += 2
	case 0x01:
		if !p.guestCode(slot, r.pc, code[:]) || code[2] != 0xf9 {
			return false
		}
		r.x[7] = 0 // the CPU number in ECX
		r.pc += 3
	default:
		return false
	}
	now := p.guestClock()
	r.x[8], r.x[2] = now&(1<<32-1), now>>32
	return true
}

// A Linux program must find the same CPU when Roomette translates it as when
// it runs here. CPUID is no privileged instruction, but some CPUs can have it
// fault in user mode, and KVM has its guests see such a CPU on any host. The
// fault then goes to Roomette's interpreter, which answers as its translator.
const (
	msrPlatform = 0xce  // bit 31: CPUID can fault
	msrFeatures = 0x140 // bit 0: it does

	shadowHidesCPUID = 1 // see shadowFeatures
)

var canHideCPUID bool

func probeMSR(register uint32) uint64

func initShadow() {
	canHideCPUID = probeMSR(msrPlatform)>>31&1 != 0
}

func shadowFeatureBits() uint64 {
	if canHideCPUID {
		return shadowHidesCPUID
	}
	return 0
}

// hideCPUID has CPUID fault on this CPU from now on. Changing it at each
// entry would cost an exit to the hypervisor, so emulate answers for all
// other programs.
func hideCPUID() {
	if c := thisCPU(); canHideCPUID && !c.hidesCPUID {
		c.hidesCPUID = true
		writeMSR(msrFeatures, readMSR(msrFeatures)|1)
	}
}

// showCPUID ends that before a virtual machine runs on this CPU. The fault
// would come before the exit to the kernel, and so reach the machine's own
// kernel, which did not ask for it.
func showCPUID() {
	if c := thisCPU(); c.hidesCPUID {
		c.hidesCPUID = false
		writeMSR(msrFeatures, readMSR(msrFeatures)&^1)
	}
}

// emulate runs a CPUID that faulted in a program of Capybara's own, which
// sees the CPU as it is.
func (p *process) emulate(r *registers) bool {
	if r.esr != 13 || r.code != 0 || !canHideCPUID {
		return false
	}
	code := p.user(r.pc, 2, vm.Read)
	if code == nil || code[0] != 0x0f || code[1] != 0xa2 {
		return false
	}
	a, b, c, d := x86CPUID(uint32(r.x[8]), uint32(r.x[7]))
	r.x[8], r.x[6], r.x[7], r.x[2] = uint64(a), uint64(b), uint64(c), uint64(d)
	r.pc += 2
	return true
}
