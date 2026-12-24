//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	exceptionLabel = " vector="
	addressLabel   = " CR2="
	extraLabel     = " error="
	elfMachine     = vm.MachineAMD64
	userMode       = "ring 3"
	vdsoName       = "__vdso_clock_gettime"
	initialFlags   = 0x202 // IF and reserved bit 1
	epollSize      = 12
	statWords      = 18
)

// Slots 0..5 hold Linux syscall arguments, 8 holds RAX. The register
// order and exception frame are shared with user_amd64.s.
type registers struct {
	x                       [15]uint64 // DI SI DX R10 R8 R9 BX CX AX R11 R12 R13 R14 R15 BP
	sp, pc, pstate, tls, gs uint64
	esr, far, irq, code     uint64
	fp                      [832 + 96]byte // see fx
}

// Offsets used by the interrupt and SYSCALL stubs in user_amd64.s.
var _ [120]byte = [unsafe.Offsetof(registers{}.sp)]byte{}
var _ [184]byte = [unsafe.Offsetof(registers{}.code)]byte{}

func hwcap() (uint64, uint64)            { return 0, 0 } // Go probes x86 features with CPUID.
func (r *registers) result(value uint64) { r.x[8] = value }
func (r *registers) second(value uint64) { r.x[2] = value }

func (r *registers) trap() uint64 {
	switch r.esr {
	case 256:
		return trapSyscall
	case 14:
		if r.code&16 != 0 {
			return vm.Exec
		}
		if r.code&2 != 0 {
			return vm.Write
		}
		return vm.Read
	}
	return 0
}
func (r *registers) pageAbort() bool { return r.code&8 == 0 && r.far < vm.Limit }
func (r *registers) cloneTLS() {
	if r.x[0]&0x80000 != 0 {
		r.tls = r.x[4]
	}
}
func setStatMode(st []uint64) { st[2], st[3] = 1, 0100444 }

func (r *registers) initFP() {
	fx := r.fx()
	fx[0], fx[1] = 0x7f, 3
	fx[24], fx[25] = 0x80, 0x1f
	if useAVX {
		fx[512] = 7
	}
}

// XSAVE with XCR0=7 needs 832 bytes aligned to 64 bytes. The first
// 512 bytes are the legacy FXSAVE format on CPUs without AVX.
var useAVX bool

func initXState()

// fx is the aligned image inside of fp. Threads are a multiple of 64 bytes
// apart, so that a copy of the registers has its image in the same place.
func (r *registers) fx() *[832]byte {
	at := uintptr(unsafe.Pointer(&r.fp[0]))
	return (*[832]byte)(unsafe.Pointer((at + 63) &^ 63))
}

var _ [0]byte = [unsafe.Sizeof(thread{}) % 64]byte{}

func enterX86(state *registers, fx *[832]byte)
func enter(r *registers) {
	// A noncanonical stack from clone or an interrupted program must
	// never cause an exception in the kernel's IRETQ or WRMSR.
	if r.sp >= vm.Limit || r.pc >= vm.Limit || r.tls >= vm.Limit || r.gs >= vm.Limit {
		r.esr, r.irq, r.far, r.code = 13, 0, r.pc, 0
		return
	}
	enterX86(r, r.fx())
}

// Translate x86-64 syscall numbers to the asm-generic IDs used by
// the shared implementation. Unsupported calls fail with ENOSYS.
func (r *registers) syscallNumber() uint64 {
	switch r.x[8] {
	case 0:
		return 63 // read
	case 1:
		return 64 // write
	case 3:
		return 57 // close
	case 5:
		return 80 // fstat
	case 9:
		return 222 // mmap
	case 10:
		return 226 // mprotect
	case 11:
		return 215 // munmap
	case 13:
		return 134 // rt_sigaction
	case 14:
		return 135 // rt_sigprocmask
	case 17:
		return 67 // pread64
	case 18:
		return 68 // pwrite64
	case 74:
		return 82 // fsync
	case 75:
		return 83 // fdatasync
	case 77:
		return 46 // ftruncate
	case 285:
		return 47 // fallocate
	case 295:
		return 69 // preadv
	case 296:
		return 70 // pwritev
	case 24:
		return 124 // sched_yield
	case 28:
		return 233 // madvise
	case 35:
		return 101 // nanosleep
	case 39:
		return 172 // getpid
	case 41:
		return 198 // socket
	case 42:
		return 203 // connect
	case 43:
		return 202 // accept
	case 50:
		return 201 // listen
	case 288:
		return 242 // accept4
	case 44:
		return 206 // sendto
	case 45:
		return 207 // recvfrom
	case 48:
		return 210 // shutdown
	case 49:
		return 200 // bind
	case 51:
		return 204 // getsockname
	case 52:
		return 205 // getpeername
	case 54:
		return 208 // setsockopt
	case 55:
		return 209 // getsockopt
	case 56:
		return 220 // clone
	case 60:
		return 93 // exit
	case 72:
		return 25 // fcntl
	case 131:
		return 132 // sigaltstack
	case 186:
		return 178 // gettid
	case 202:
		return 98 // futex
	case 204:
		return 123 // sched_getaffinity
	case 228:
		return 113 // clock_gettime
	case 231:
		return 94 // exit_group
	case 232, 281:
		return 22 // epoll_wait/pwait
	case 233:
		return 21 // epoll_ctl
	case 257:
		return 56 // openat
	case 262:
		return 79 // newfstatat
	case 290:
		return 19 // eventfd2
	case 291:
		return 20 // epoll_create1
	case 318:
		return 278 // getrandom
	case sysShadow, sysControl:
		return r.x[8]
	}
	return unsupported
}

func (p *process) archCall(t *thread) uint64 {
	switch t.x[8] {
	case 2: // open
		return p.openInfo(t.x[0], t.x[1])
	case 4: // stat
		return p.statInfo(p.infoData(t.x[0]), t.x[1])
	case 158: // arch_prctl(ARCH_SET_FS)
		if t.x[0] != 0x1002 || t.x[1] >= vm.Limit {
			return invalid
		}
		t.tls = t.x[1]
		return 0
	}
	return unsupported
}

func (r *registers) exceptionDetail() uint64 { return r.code }
