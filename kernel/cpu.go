//go:build baremetal

package main

import "unsafe"

// A process has as many CPUs as its configuration asks for, from its start to
// its end. One of them, its home, wakes blocked threads and removes the
// process. One lock guards the whole kernel, and a CPU holds it except while
// it runs a user program or sleeps. CPU 0 also has the devices' interrupts,
// the shell and the management service. It alone starts and stops processes.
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

	// For another CPU that takes memory away from a process (mmu_amd64.go).
	inUser uint32
	flush  bool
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
	big      struct{ next, serving uint32 }
)

func thisCPU() *processor

//go:noescape
func acquire(lock *struct{ next, serving uint32 })

//go:noescape
func releaseLock(lock *struct{ next, serving uint32 })

func lock() {
	acquire(&big)
	for dying != 0 {
		pause() // another CPU crashed
	}
	c := thisCPU()
	c.turns++
	if c.flush {
		c.flush = false
		invalidate()
	}
}

func unlock() { releaseLock(&big) }

// resume runs a user program, without the lock, until its next exception.
func resume(r *registers) {
	in := uintptr(unsafe.Pointer(&thisCPU().inUser))
	store32(in, 1)
	unlock()
	enter(r)
	store32(in, 0)
	lock()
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
}

// secondaryMain is where the other CPUs arrive, on their own stacks.
func secondaryMain() {
	c := thisCPU()
	initSecondary(int(c.index))
	barrier()
	store32(uintptr(unsafe.Pointer(&started)), c.index)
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
	for processes[slot] == p {
		unlock()
		pause()
		lock()
	}
}
