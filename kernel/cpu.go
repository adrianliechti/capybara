//go:build baremetal

package main

import "unsafe"

// Every process belongs to one CPU from its start to its end. Only that CPU
// uses its address space, so no translation ever has to be invalidated
// elsewhere. One lock guards the whole kernel, and a CPU holds it except
// while it runs a user program or sleeps. CPU 0 also has the devices'
// interrupts, the shell and the management service. It alone starts and
// stops processes.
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

func lock()   { acquire(&big) }
func unlock() { releaseLock(&big) }

// resume runs a user program, without the lock, until its next exception.
func resume(r *registers) {
	unlock()
	enter(r)
	lock()
}

// startCPUs runs last in the initialization of the kernel.
func startCPUs() {
	cpus[0], cpuCount = thisCPU(), 1
	wanted := min(int(load32(bootCPUs)), maxCPUs)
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

// kick has the CPU of a process look at it again.
func (p *process) kick() {
	if p.cpu != int(thisCPU().index) {
		sendKick(p.cpu)
	}
}

// chooseCPU returns the CPU with the fewest guests. The shell counts as one.
func chooseCPU() int {
	var load [maxCPUs]int
	load[0] = 1
	for _, p := range processes {
		if p != nil && !p.tool && !p.admin {
			load[p.cpu]++
		}
	}
	best := 0
	for i := range load[:cpuCount] {
		if load[i] < load[best] {
			best = i
		}
	}
	return best
}

// end removes a process at once, without a message.
func (p *process) end() {
	if p.cpu == int(thisCPU().index) {
		p.remove()
		return
	}
	// Its CPU may be running it, and must be the one that lets go of it.
	slot := p.slot
	p.exited, p.silent = true, true
	p.kick()
	for processes[slot] == p {
		unlock()
		pause()
		lock()
	}
}
