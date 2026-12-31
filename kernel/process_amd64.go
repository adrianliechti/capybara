//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	directFile     = 0x4000
	directoryOnly  = 0x10000
	noFollow       = 0x20000
	exceptionLabel = " vector="
	addressLabel   = " CR2="
	extraLabel     = " error="
	elfMachine     = vm.MachineAMD64
	userMode       = "ring 3"
	vdsoName       = "__vdso_clock_gettime"
	vdsoVersion    = "LINUX_2.6"
	vdsoHash       = 0x03ae75f6 // ELF hash of vdsoVersion
	initialFlags   = 0x202      // IF and reserved bit 1
	epollSize      = 12
	statWords      = 18
	statDevice     = 5 // st_rdev
)

// Slots 0..5 hold Linux syscall arguments, 8 holds RAX. The register
// order and exception frame are shared with user_amd64.s.
type registers struct {
	x                       [15]uint64 // DI SI DX R10 R8 R9 BX CX AX R11 R12 R13 R14 R15 BP
	sp, pc, pstate, tls, gs uint64
	esr, far, irq, code     uint64
	fp                      [832 + 88]byte // see fx

	// Only the shadow MMU's frame has a scale, see setClock.
	clock, clockAt, clockScale, clocks uint64
	_                                  [2]uint64 // for the size of a thread
}

// Offsets used by the interrupt and SYSCALL stubs in user_amd64.s.
var _ [120]byte = [unsafe.Offsetof(registers{}.sp)]byte{}
var _ [184]byte = [unsafe.Offsetof(registers{}.code)]byte{}
var _ [1112]byte = [unsafe.Offsetof(registers{}.clock)]byte{}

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
	if r.x[0]&cloneSetTLS != 0 {
		r.tls = r.x[4]
	}
}
func (r *registers) childTID() uint64      { return r.x[3] }
func setStatMode(st []uint64, mode uint64) { st[2], st[3] = 1, mode }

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

func initXState() uint32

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
	case 99:
		return 179 // sysinfo
	case 137:
		return 43 // statfs
	case 138:
		return 44 // fstatfs
	case 309:
		return 168 // getcpu
	case 118:
		return 148 // getresuid
	case 120:
		return 150 // getresgid
	case 12:
		return 214 // brk
	case 27:
		return 232 // mincore
	case 36:
		return 102 // getitimer
	case 38:
		return 103 // setitimer
	case 222:
		return 107 // timer_create
	case 224:
		return 108 // timer_gettime
	case 223:
		return 110 // timer_settime
	case 226:
		return 111 // timer_delete
	case 229:
		return 114 // clock_getres
	case 63:
		return 160 // uname
	case 96:
		return 169 // gettimeofday
	case 97:
		return 163 // getrlimit
	case 160:
		return 164 // setrlimit
	case 98:
		return 165 // getrusage
	case 302:
		return 261 // prlimit64
	case 266:
		return 36 // symlinkat
	case 280:
		return 88 // utimensat
	case 16:
		return 29 // ioctl
	case 15:
		return 139 // rt_sigreturn
	case 62:
		return 129 // kill
	case 130:
		return 133 // rt_sigsuspend
	case 128:
		return 137 // rt_sigtimedwait
	case 127:
		return 136 // rt_sigpending
	case 200:
		return 130 // tkill
	case 234:
		return 131 // tgkill
	case 59:
		return 221 // execve
	case 61:
		return 260 // wait4
	case 102:
		return 174 // getuid
	case 104:
		return 176 // getgid
	case 107:
		return 175 // geteuid
	case 108:
		return 177 // getegid
	case 109:
		return 154 // setpgid
	case 110:
		return 173 // getppid
	case 112:
		return 157 // setsid
	case 115:
		return 158 // getgroups
	case 124:
		return 156 // getsid
	case 157:
		return 167 // prctl
	case 121:
		return 155 // getpgid
	case 247:
		return 95 // waitid
	case 8:
		return 62 // lseek
	case 19:
		return 65 // readv
	case 20:
		return 66 // writev
	case 32:
		return 23 // dup
	case 40:
		return 71 // sendfile
	case 275:
		return 76 // splice
	case 326:
		return 285 // copy_file_range
	case 46:
		return 211 // sendmsg
	case 47:
		return 212 // recvmsg
	case 76:
		return 45 // truncate
	case 79:
		return 17 // getcwd
	case 80:
		return 49 // chdir
	case 81:
		return 50 // fchdir
	case 91:
		return 52 // fchmod
	case 95:
		return 166 // umask
	case 217:
		return 61 // getdents64
	case 258:
		return 34 // mkdirat
	case 263:
		return 35 // unlinkat
	case 264:
		return 38 // renameat
	case 267:
		return 78 // readlinkat
	case 268:
		return 53 // fchmodat
	case 269:
		return 48 // faccessat
	case 292:
		return 24 // dup3
	case 293:
		return 59 // pipe2
	case 316:
		return 276 // renameat2
	case 319:
		return 279 // memfd_create
	case 436, 439, 452:
		return r.x[8]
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
	case 25:
		return 216 // mremap
	case 13:
		return 134 // rt_sigaction
	case 14:
		return 135 // rt_sigprocmask
	case 17:
		return 67 // pread64
	case 18:
		return 68 // pwrite64
	case 162:
		return 81 // sync
	case 306:
		return 267 // syncfs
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
	case 327:
		return 286 // preadv2
	case 328:
		return 287 // pwritev2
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
	case 53:
		return 199 // socketpair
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
	case 73:
		return 32 // flock
	case 131:
		return 132 // sigaltstack
	case 186:
		return 178 // gettid
	case 202:
		return 98 // futex
	case 218:
		return 96 // set_tid_address
	case 230:
		return 115 // clock_nanosleep
	case 145:
		return 120 // sched_getscheduler
	case 143:
		return 121 // sched_getparam
	case 204:
		return 123 // sched_getaffinity
	case 228:
		return 113 // clock_gettime
	case 231:
		return 94 // exit_group
	case 23, 270:
		return 72 // select, pselect6
	case 271:
		return 73 // ppoll
	case 441:
		return 441 // epoll_pwait2
	case 232, 281:
		return 22 // epoll_wait/pwait
	case 233:
		return 21 // epoll_ctl
	case 257:
		return 56 // openat
	case 262:
		return 79 // newfstatat
	case 332:
		return 291 // statx
	case 260:
		return 54 // fchownat
	case 93:
		return 55 // fchown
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
	a, b, c := t.x[0], t.x[1], t.x[2]
	switch t.x[8] {
	case 2:
		return p.fileOp(56, atCWD, a, b, c, 0)
	case 4:
		return p.fileOp(79, atCWD, a, b, 0, 0)
	case 6: // lstat
		return p.fileOp(79, atCWD, a, b, 0x100, 0)
	case 92, 94: // chown, lchown
		flags := uint64(0)
		if t.x[8] == 94 {
			flags = 0x100
		}
		return p.fileOp(54, atCWD, a, b, c, flags)
	case 7:
		return p.pollMany(t, a, b, c, 0, 0, true)
	case 21:
		return p.fileOp(48, atCWD, a, b, 0, 0)
	case 22:
		return p.newPipe(a, 0)
	case 33:
		return p.dup(a, b, false)
	case 34: // pause, with the current signal mask
		t.status, t.deadline = suspending, 0
		thisCPU().yield = true
		return 0
	case 37: // alarm shares ITIMER_REAL with setitimer
		now, it := counter(), &p.timers[0]
		left := it.deadline - min(now, it.deadline)
		old := left / p.hz
		if left != 0 && (old == 0 || left%p.hz >= p.hz/2) {
			old++
		}
		*it = intervalTimer{}
		if seconds := uint64(uint32(a)); seconds != 0 {
			it.deadline = now + min(seconds, (^uint64(0)-now)/p.hz)*p.hz
			p.kick()
		}
		return old
	case 82:
		return p.fileOp(38, atCWD, a, atCWD, b, 0)
	case 83:
		return p.fileOp(34, atCWD, a, b, 0, 0)
	case 84:
		return p.fileOp(35, atCWD, a, 0x200, 0, 0)
	case 87:
		return p.fileOp(35, atCWD, a, 0, 0, 0)
	case 88:
		return p.fileOp(36, a, atCWD, b, 0, 0)
	case 89:
		return p.fileOp(78, atCWD, a, b, c, 0)
	case 90:
		return p.fileOp(53, atCWD, a, b, 0, 0)
	case 57: // fork
		return p.fork(t, 17, 0)
	case 58: // vfork
		return p.fork(t, 0x4111, 0)
	case 111:
		return p.pgid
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
