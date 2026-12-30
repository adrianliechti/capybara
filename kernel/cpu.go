//go:build baremetal

package main

import "unsafe"

// A process has as many CPUs as its configuration asks for, from its start to
// its end. One of them, its home, wakes blocked threads and removes the
// process. The kernel lock protects scheduling, memory and descriptors.
// Clock queries, descriptor flags, small pipe and local TCP transfers,
// and anonymous faults can share stable tables. CPU 0 handles interrupts,
// the shell and management. It alone starts and stops top-level applications.
const (
	maxCPUs   = 8
	firstCPU  = 0x40600000 // stack of CPU 0, see _start
	stackSize = blockSize
	stackLow  = pageSize // the state of the CPU is below its stack
)

// processor is at the start of the CPU's stack, where assembly finds it by
// rounding the stack pointer down. Offsets are also in boot_*.s and user_*.s.
type processor struct {
	g     [4]uintptr // stack bounds and guards for Go's function prologues
	tls   [2]uintptr // where AMD64's ABI0 wrappers find g
	irqs  uint32     // see irq.go
	index uint32
	archCPU

	active    *process // whose address space the CPU uses, if any
	turn      int      // slot that ran last
	nextTimer uint64   // when the scheduler looks at blocked threads again
	timerAt   uint64   // when the one-shot timer fires, or zero
	yield     bool     // the thread that runs has to stop
	asleep    bool     // in idle, without a kick on its way
	away      bool     // others may have the kernel while the disk works
	turns     uint32   // how often it had the kernel, see superviseMachine
	waits     bool     // for the disk work of another CPU
	provoked  byte     // see crashCommand

	// stopUser can interrupt a CPU that is reentering the same thread.
	inUser   uint32
	stop     uint32
	reading  uint32 // in a bounded shared operation, see tryRead
	flush    bool
	parallel bool // a recent operation could use shared access
	batch    faultBatch
	parked   bool
	lastPark uint64
	checked  *pipe // pipe with no observers, until the next writer

	selected  int    // thread slot running on this CPU
	preferred int    // private waiter to run next, or -1
	ticket    uint32 // protected by the kernel lock
}

var (
	_ [48]byte = [unsafe.Offsetof(processor{}.irqs)]byte{}
	_ [56]byte = [unsafe.Offsetof(processor{}.archCPU)]byte{}
	_ [stackLow - unsafe.Sizeof(processor{})]byte
)

var (
	cpus     [maxCPUs]*processor
	cpuCount int
	started  uint32 // CPUs that have arrived in secondaryMain
	// Only the next owner needs to see a release. Space the grants
	// apart so that passing the lock does not also invalidate every
	// other waiter's cache line.
	big struct {
		_      [128]byte
		next   uint32
		_      [124]byte
		grants [maxCPUs]grant
		_      [128]byte
	}
	readers uint32 // CPUs that can enter a parallel call, protected by big
)

func thisCPU() *processor

//go:noescape
func takeTicket(next, serving *uint32)

//go:noescape
func advanceTicket(serving *uint32)

func acquire(lock *struct{ next, serving uint32 })     { takeTicket(&lock.next, &lock.serving) }
func releaseLock(lock *struct{ next, serving uint32 }) { advanceTicket(&lock.serving) }

// releaseFlag stores zero with release ordering.
func releaseFlag(addr uintptr)

type grant struct {
	value uint32
	_     [124]byte
}

// enterQueue and passQueue use the low three ticket bits and a
// 128-byte stride. Each CPU can have at most one ticket outstanding.
// The first grant starts at zero. Each release stores the full next
// ticket, so an old grant in a reused slot cannot admit a new owner,
// including when the ticket number wraps.
var (
	_ [8]byte   = [maxCPUs]byte{}
	_ [128]byte = [unsafe.Sizeof(grant{})]byte{}
)

//go:noescape
func enterQueue(next, base *uint32) uint32

//go:noescape
func passQueue(base *uint32, next uint32)

//go:noescape
func queueBusy(next, base *uint32) bool

func lock() {
	ticket := enterQueue(&big.next, &big.grants[0].value)
	// Taking a ticket stops new readers. A CPU that already announced
	// itself either finishes one bounded operation or sees the ticket
	// and backs out. No reader can sleep or take big.
	if readers != 0 {
		barrier()
		for i, c := range cpus[:cpuCount] {
			if readers&(1<<i) != 0 {
				for load32(uintptr(unsafe.Pointer(&c.reading))) != 0 {
					pause()
				}
			}
		}
		barrier()
		// Drain only after all refills have finished. The allocator and
		// family counters are now exclusively ours again.
		for i, c := range cpus[:cpuCount] {
			if readers&(1<<i) != 0 {
				if c.checked != nil {
					c.checked = nil
				}
				if c.batch.n != 0 {
					c.batch.drop(&c.active.memory)
				}
			}
		}
	}
	for dying != 0 {
		pause() // another CPU crashed
	}
	c := thisCPU()
	c.ticket = ticket
	c.turns++
	if c.flush {
		c.flush = false
		invalidate()
	}
}

func unlock() { passQueue(&big.grants[0].value, thisCPU().ticket+1) }

// stopUser is called with the kernel lock. A CPU waiting to perform
// a parallel call can have interrupts masked. Ask it to join the lock
// queue as well as interrupting it in case it has reached user mode.
func (c *processor) stopUser() {
	in := uintptr(unsafe.Pointer(&c.inUser))
	if load32(in) != 0 {
		stop := uintptr(unsafe.Pointer(&c.stop))
		store32(stop, 1)
		sendKick(int(c.index))
		for load32(in) != 0 {
			pause()
		}
		store32(stop, 0)
	}
}

// A native thread owns its registers while inUser is set. Its identity
// is fixed until all CPUs have left this address space. Return immediately
// for an interrupt or unhandled fault. Check signals and scheduling
// even in a long sequence of independent calls. A shadow guest (nil t)
// must always return its system calls to its own Linux kernel.
func resume(r *registers, t *thread) {
	c := thisCPU()
	p := c.active
	in := uintptr(unsafe.Pointer(&c.inUser))
	bit := uint32(1) << c.index
	// Only make writers check CPUs that recently tried a parallel
	// operation. The first such call goes through ordinary dispatch.
	shared := t != nil && c.parallel
	c.parallel = false
	if shared {
		readers |= bit
	}
	store32(in, 1)
	unlock()
	for i := 0; ; i++ {
		enter(r)
		if t == nil || i == 255 || r.irq != 0 {
			break
		}
		if why := r.trap(); why != trapSyscall {
			if !shared || !r.pageAbort() || !c.tryRead(shared) {
				break
			}
			ok := p.parallelFault(c, r.far, why)
			c.endRead()
			if ok {
				continue
			}
			break
		}
		n := r.syscallNumber()
		switch n {
		case 232: // mincore
			// Checking the result vector first makes a short query
			// read-only with respect to the page tables. Larger ranges
			// and faults in the vector use ordinary dispatch.
			if r.x[1] > 32*pageSize || !c.tryRead(shared) {
				goto done
			}
			if !p.resident(r.x[2], (r.x[1]+pageMask)/pageSize, true) {
				c.endRead()
				goto done
			}
			r.result(p.mincore(r.x[0], r.x[1], r.x[2]))
			c.endRead()
		case 124: // sched_yield
			if !shared || !c.tryRead(shared) {
				goto done
			}
			alone := p.noYieldTarget(c)
			c.endRead()
			if !alone {
				c.parallel = false
				goto done
			}
			r.result(0)
		case 166: // umask
			r.result(p.setUmask(r.x[0]))
		case 172: // getpid
			r.result(p.pid)
		case 173: // getppid
			if p.parent == 0 {
				r.result(0)
			} else {
				if !c.tryRead(shared) {
					goto done
				}
				r.result(p.parentPID())
				c.endRead()
			}
		case 178: // gettid
			r.result(t.tid)
		case 174, 175, 176, 177: // getuid, geteuid, getgid, getegid
			r.result(0)
		case 25: // F_GETFD, F_SETFD, F_GETFL, F_SETFL, F_GETPIPE_SZ
			switch r.x[1] {
			case 1, 2, 3, 4, 1032:
			default:
				goto done
			}
			if !c.tryRead(shared) {
				goto done
			}
			r.result(p.fcntl(t, r.x[0], r.x[1], r.x[2]))
			c.endRead()
		case 63, 64: // read, write
			// Only probe the descriptor if we already have shared
			// access. The first transfer in fileIO opts this CPU in.
			if !shared || !c.tryRead(shared) {
				goto done
			}
			result, ok := p.parallelIO(c, r.x[0], r.x[1], r.x[2], n == 64)
			c.endRead()
			if !ok {
				c.parallel = false
				goto done
			}
			r.result(result)
		case 113, 114, 169: // clock_gettime, clock_getres, gettimeofday
			if !c.tryRead(shared) {
				goto done
			}
			addr := r.x[1]
			if n == 169 {
				addr = r.x[0]
			}
			if !p.resident(addr, 16, true) {
				c.endRead()
				goto done
			}
			r.result(p.clockCall(t, n, r.x[0], r.x[1]))
			c.endRead()
		default:
			goto done
		}
	}
done:
	releaseFlag(in) // publish user stores before a peer takes a snapshot
	lock()
	if shared {
		readers &^= bit
	}
}

// Announce before testing the ticket queue. The paired full barriers
// here and in lock prevent both sides missing each other. Release the
// per-CPU flag before trying to acquire the kernel lock on a slow path.
func (c *processor) tryRead(shared bool) bool {
	c.parallel = true
	if !shared {
		return false
	}
	flag := uintptr(unsafe.Pointer(&c.reading))
	// A queued writer gets priority. Wait for the current queue
	// to drain without forcing all the readers into it. Join it
	// after one full round, or immediately on a stop request.
	if exclusive() {
		issued := uintptr(unsafe.Pointer(&big.next))
		start := load32(issued)
		for exclusive() {
			if load32(uintptr(unsafe.Pointer(&c.stop))) != 0 || load32(issued)-start >= maxCPUs {
				return false
			}
			pause()
		}
	}
	store32(flag, 1)
	barrier()
	if exclusive() {
		store32(flag, 0)
		return false
	}
	barrier()
	return true
}

func (c *processor) endRead() {
	releaseFlag(uintptr(unsafe.Pointer(&c.reading)))
}

// A grant for the next unissued ticket means the queue is empty.
// Check the tail again in case a writer arrived during the lookup.
func exclusive() bool {
	return queueBusy(&big.next, &big.grants[0].value)
}

// startCPUs runs last in the initialization of the kernel.
func startCPUs() {
	cpus[0], cpuCount = thisCPU(), 1
	wanted := min(wantedCPUs(), maxCPUs)
	for i := 1; i < wanted; i++ {
		block := frames.Block()
		if block == 0 {
			break
		}
		base := direct(uintptr(block))
		zeroPage(base)
		c := (*processor)(unsafe.Pointer(base))
		c.g = [4]uintptr{base, base + stackSize, base + stackLow, base + stackLow}
		c.tls[0], c.index = base, uint32(i)
		cpus[i] = c
		start := counter()
		if startCPU(i, uintptr(block)) {
			for load32(uintptr(unsafe.Pointer(&started))) != uint32(i) && counter()-start < frequency() {
			}
		}
		if load32(uintptr(unsafe.Pointer(&started))) != uint32(i) {
			// It may still arrive, so its stack stays reserved.
			cpus[i] = nil
			printText("CPU ")
			printNumber(uint64(i))
			printText(" does not start\n")
			break
		}
		cpuCount++
	}
	checkNetworkCPU(0)
}

// secondaryMain is where the other CPUs arrive, on their own stacks.
func secondaryMain() {
	c := thisCPU()
	initSecondary(int(c.index))
	barrier()
	store32(uintptr(unsafe.Pointer(&started)), c.index)
	checkNetworkCPU(c.index)
	lock()
	for {
		step()
	}
}

// kick has the home of a process look at it again.
func (p *process) kick() {
	if p.cpu != int(thisCPU().index) {
		sendKick(p.cpu)
	}
}

func (p *process) uses(cpu uint32) bool { return p.cpus>>(cpu&31)&1 != 0 }

// share wakes a CPU of the process that sleeps, for a thread that can run.
func (p *process) share() {
	if mask := spinning & p.cpus; mask != 0 {
		spinning &^= mask & -mask // release one of the polling CPUs
		return
	}
	for i, c := range cpus[:cpuCount] {
		if p.uses(uint32(i)) && c.asleep && c != thisCPU() {
			c.asleep = false
			sendKick(i)
			return
		}
	}
}

// chooseCPUs assigns the CPUs with the fewest guests. The shell counts as one.
func (p *process) chooseCPUs(n int) {
	var load [maxCPUs]int
	load[0] = 1
	for _, q := range processes {
		for i := range load {
			if q != nil && q != p && !q.tool && !q.admin && q.uses(uint32(i)) {
				load[i]++
			}
		}
	}
	p.cpus = 0
	for range min(n, cpuCount) {
		best := -1
		for i := range load[:cpuCount] {
			if !p.uses(uint32(i)) && (best < 0 || load[i] < load[best]) {
				best = i
			}
		}
		if p.cpus == 0 {
			p.cpu = best
		}
		p.cpus |= 1 << (uint(best) & 31)
	}
}

// leave has this CPU let go of a process that ended.
func (c *processor) leave() {
	if p := c.active; p != nil && (p.exited || p.execing) {
		p.deactivate()
	}
}

// evacuate waits until no other CPU uses the address space. This CPU has let
// go of its own, so that two of them never wait for each other.
func (p *process) evacuate() {
	for i, c := range cpus[:cpuCount] {
		for c != nil && c != thisCPU() && c.active == p {
			sendKick(i)
			unlock()
			pause()
			lock()
		}
	}
}

// end removes a process at once, without a message.
func (p *process) end() {
	for p.execing {
		thisCPU().leave()
		breathe()
	}
	if p.cpu == int(thisCPU().index) {
		p.exited = true
		p.remove()
		return
	}
	// Its CPU may be running it, and must be the one that lets go of it.
	slot := p.slot
	p.exited, p.silent = true, true
	thisCPU().leave()
	p.kick()
	for processSlots[slot] == p {
		unlock()
		pause()
		lock()
	}
}

// Only the home CPU completes waits. On any CPU, a runnable
// sibling or another process warrants a normal scheduler pass.
// The shared path remains interruptible and bounded by resume.
func (p *process) noYieldTarget(c *processor) bool {
	if p.stopped || p.exited || p.execing || p.pending.bits != 0 {
		return false
	}
	for _, q := range processes {
		if q != nil && q != p && q.uses(c.index) {
			return false
		}
	}
	for i := range p.threads[:p.threadEnd] {
		t := &p.threads[i]
		if t.running || t.status == unused {
			continue
		}
		if t.status == runnable || t.pending.bits != 0 {
			return false
		}
		if p.cpu != int(c.index) || t.status == waiting || t.status == sleeping {
			continue
		}
		if t.status != polling || !p.idleEpoll(t.blocked) {
			return false
		}
	}
	return true
}

// Sole writers hold the kernel lock. Each polling CPU checks its bit
// without taking the lock and must reacquire the lock before scheduling.
var spinning uint32

// During a burst of futex sleeps, a thread may become runnable before
// the CPU can finish going idle. Poll only on the first idle pass and
// never beyond the next timer deadline.
func (c *processor) shortIdle() {
	mask := uint32(1) << c.index
	spinning |= mask
	until := min(c.nextTimer, counter()+frequency()/250000)
	unlock()
	for load32(uintptr(unsafe.Pointer(&spinning)))&mask != 0 && counter() < until {
		pause()
	}
	lock()
	spinning &^= mask
}
