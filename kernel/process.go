//go:build baremetal

package main

import (
	"unsafe"

	"wingman-os/internal/vm"
)

// Full AArch64 trap frame. See user_arm64.s.
type registers struct {
	x                   [31]uint64
	sp, pc, pstate, tls uint64
	fpcr, fpsr          uint64
	esr, far, irq       uint64
	v                   [32][2]uint64
}

func enter(state *registers)
func armTimer(deadline uint64)

const (
	unused = iota
	runnable
	sleeping
	waiting
	polling
	reading
)

type thread struct {
	registers
	status               int
	tid, deadline, futex uint64
}

type process struct {
	poller
	memory
	threads                [32]thread
	tid                    uint64
	current                int
	yield, exited          bool
	tool                   bool
	output                 int
	exitCode               uint64
	hz                     uint64
	wallSeconds, wallTicks uint64
	input                  [4096]byte
	head, tail             uint64
}

var guest process

func (p *process) initialStack(debian bool, cmd, arg []byte) bool {
	const top = vm.Limit - vm.Page
	if !p.space.Set(top-8<<20, 8<<20, vm.Read|vm.Write, false) {
		return false
	}
	base := uint64(top - vm.Page)
	b := p.user(base, vm.Page, vm.Write)
	if len(b) == 0 || !randomBytes(b[512:528]) {
		return false
	}
	words := (*[64]uint64)(unsafe.Pointer(&b[0]))
	// argc, argv, envp and the ELF auxiliary vector consumed by rt0_go.
	words[0] = 3
	mode := "WINGMAN_GUEST=busybox"
	if debian {
		mode = "WINGMAN_GUEST=debian"
	}
	// Three arguments for either executable. The shell provides one
	// bounded argument to the network tool without shell expansion.
	at := 1024
	if p.tool {
		words[1] = base + uint64(at)
		at += copy(b[at:], "nettool") + 1
		words[2] = base + uint64(at)
		at += copy(b[at:], cmd) + 1
		words[3] = base + uint64(at)
		at += copy(b[at:], arg) + 1
	} else {
		for i, s := range [...]string{"roomette", "-memory", "128"} {
			words[i+1] = base + uint64(at)
			at += copy(b[at:], s) + 1
		}
	}
	dns := "WINGMAN_DNS="
	if network.Up() {
		dns = "WINGMAN_DNS=10.0.2.3:53"
	}
	for i, arg := range [...]string{
		mode, dns, "GOMAXPROCS=1",
		"GODEBUG=asyncpreemptoff=1,containermaxprocs=0,updatemaxprocs=0",
	} {
		words[i+5] = base + uint64(at)
		at += copy(b[at:], arg) + 1
	}
	words[10], words[11] = 6, vm.Page     // AT_PAGESZ
	words[12], words[13] = 16, 3          // AT_HWCAP: FP, ASIMD
	words[14], words[15] = 25, base+512   // AT_RANDOM
	words[16], words[17] = 9, p.exe.Entry // AT_ENTRY
	t := &p.threads[0]
	p.tid = 1
	t.status, t.tid = runnable, 1
	t.sp, t.pc, t.pstate = base, p.exe.Entry, 0x340 // EL0t, IRQ enabled
	return true
}

func printNumber(n uint64) {
	if n >= 10 {
		printNumber(n / 10)
	}
	put(byte(n%10) + '0')
}

func runRoomette(debian bool) {
	if runUser(debian, nil, nil) {
		printText("Roomette exited with status ")
		printNumber(guest.exitCode)
		put('\n')
	}
}

func runUser(debian bool, cmd, arg []byte) bool {
	p := &guest
	*p = process{tool: len(cmd) != 0}
	p.hz = frequency()
	// PL031 supplies UTC seconds. Interpolate from the virtual counter.
	p.wallSeconds, p.wallTicks = uint64(load32(0x09010000)), counter()
	if !p.start(p.tool) {
		if p.tool {
			printText("network utility is missing\n")
		} else if debian {
			printText("Start Wingman with task run:debian to load the Debian image.\n")
		} else {
			printText("Start Wingman with task run:roomette to load Roomette.\n")
		}
		return false
	}
	if !p.initialStack(debian, cmd, arg) {
		printText("Unable to initialize user stack or VirtIO RNG.\n")
		switchRoot(rootTable)
		return false
	}
	if !p.tool {
		printText("Starting Roomette at EL0. Type exit to return, Ctrl-] to stop.\n")
	}
	timerIRQ(true)
	p.run()
	network.Reset()
	armTimer(0)
	timerIRQ(false)
	switchRoot(rootTable)
	return true
}

func (p *process) run() {
	p.yield = true
	for !p.exited {
		if p.yield {
			p.yield = false
			p.schedule()
			if p.exited {
				return
			}
		}
		t := &p.threads[p.current]
		enter(&t.registers)
		if t.irq != 0 {
			finishIRQ()
			p.yield = true
			continue
		}
		switch t.esr >> 26 {
		case 0x15: // SVC64
			t.x[0] = p.call(t)
			continue
		case 0x20: // instruction abort
			if p.fault(t.far, vm.Exec) {
				continue
			}
		case 0x24: // data abort
			access := uint64(vm.Read)
			if t.esr&(1<<6) != 0 {
				access = vm.Write
			}
			if p.fault(t.far, access) {
				continue
			}
		}
		printText("\nUser exception ESR=")
		printHex(t.esr)
		printText(" PC=")
		printHex(t.pc)
		printText(" FAR=")
		printHex(t.far)
		printText(" LR=")
		printHex(t.x[30])
		put('\n')
		p.exitCode = 128
		return
	}
}

// One CPU, round-robin runnable threads. The virtual timer preempts EL0
// and wakes WFI when the earliest blocked thread reaches its timeout.
func (p *process) schedule() {
	for {
		serviceNetwork()
		p.receive()
		if p.exited {
			return
		}
		now := counter()
		deadline := now + p.hz/100
		ready := -1
		for i := 1; i <= len(p.threads); i++ {
			id := (p.current + i) % len(p.threads)
			t := &p.threads[id]
			if t.status == unused {
				continue
			}
			p.wakePoll(t)
			if t.status == reading && p.head != p.tail {
				t.status = runnable
				t.x[0] = p.readConsole(t, t.x[1], t.x[2])
			}
			if t.status != runnable && t.deadline != 0 {
				if now >= t.deadline {
					if t.status == waiting {
						t.x[0] = timedOut
					}
					t.status = runnable
				} else {
					deadline = min(deadline, t.deadline)
				}
			}
			if t.status == runnable && ready < 0 {
				ready = id
			}
		}
		armTimer(deadline)
		if ready >= 0 {
			p.current = ready
			return
		}
		waitIRQ()
		armTimer(0)
	}
}

// Capture input even during guest startup. Ctrl-] always returns control
// to Wingman, independent of the line discipline in the Linux guest.
func (p *process) receive() {
	for load32(uart+0x18)&(1<<4) == 0 {
		ch := byte(load32(uart))
		if ch == 29 || p.tool && ch == 3 {
			if p.tool {
				pendingInput.head = pendingInput.tail
				printText("^C\n")
			} else {
				printText("\nGuest stopped.\n")
			}
			p.exited, p.exitCode = true, 130
			return
		}
		if p.tool {
			queueInput(ch)
			continue
		}
		if p.tail-p.head < uint64(len(p.input)) {
			p.input[p.tail%uint64(len(p.input))] = ch
			p.tail++
		}
	}
}

func (p *process) readConsole(t *thread, addr, count uint64) uint64 {
	if count == 0 {
		return 0
	}
	if p.head == p.tail {
		t.status, t.deadline = reading, 0
		p.yield = true
		return 0
	}
	n := min(count, p.tail-p.head)
	dst := p.user(addr, n, vm.Write)
	if dst == nil {
		return badAddress
	}
	for i := range dst {
		dst[i] = p.input[p.head%uint64(len(p.input))]
		p.head++
	}
	return n
}
