//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const trapSyscall = 8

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
	processInfo
	memory
	threads                [32]thread
	tid                    uint64
	current                int
	yield, exited          bool
	tool                   bool
	output                 int
	exitCode               uint64
	hz                     uint64
	nextTimer              uint64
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
	mode := "CAPYBARA_GUEST=busybox"
	if debian {
		mode = "CAPYBARA_GUEST=debian"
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
	link := "CAPYBARA_NETWORK=off"
	if network.Up() {
		link = "CAPYBARA_NETWORK=on"
	}
	for i, arg := range [...]string{
		mode, link, "GOMAXPROCS=1",
		"GODEBUG=asyncpreemptoff=1,containermaxprocs=0,updatemaxprocs=0",
	} {
		words[i+5] = base + uint64(at)
		at += copy(b[at:], arg) + 1
	}
	p.auxv = [10]uint64{
		6, vm.Page, // AT_PAGESZ
		16, hwcap(), // AT_HWCAP
		25, base + 512, // AT_RANDOM
		9, p.exe.Entry, // AT_ENTRY
		0, 0, // AT_NULL
	}
	copy(words[10:], p.auxv[:])
	t := &p.threads[0]
	p.tid = 1
	t.status, t.tid = runnable, 1
	t.sp, t.pc, t.pstate = base, p.exe.Entry, initialFlags
	t.initFP()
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
		guest.shadow.report()
	}
}

func runUser(debian bool, cmd, arg []byte) bool {
	p := &guest
	*p = process{tool: len(cmd) != 0}
	p.hz = frequency()
	// Interpolate from the RTC snapshot using the CPU counter.
	p.wallSeconds, p.wallTicks = wallTime(), counter()
	if !p.start(p.tool) {
		if p.tool {
			printText("network utility is missing\n")
		} else if debian {
			printText("Start Capybara with task run:debian to load the Debian image.\n")
		} else {
			printText("Start Capybara with task run:roomette to load Roomette.\n")
		}
		return false
	}
	if !p.initialStack(debian, cmd, arg) {
		printText("Unable to initialize user stack or VirtIO RNG.\n")
		switchRoot(rootTable)
		return false
	}
	if !p.tool {
		printText("Starting Roomette at " + userMode + ". Type exit to return, Ctrl-] to stop.\n")
	}
	timerIRQ(true)
	p.run()
	network.Reset()
	disarmTimer()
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
			p.yield = !early(p.nextTimer)
			continue
		}
		reason := t.trap()
		if reason == trapSyscall {
			t.result(p.call(t))
			continue
		}
		if reason != 0 && p.fault(t.far, reason) {
			continue
		}
		printText("\nUser exception")
		printException(t.esr, t.pc, t.far, t.exceptionDetail())
		if code := p.user(t.pc, 16, vm.Read); code != nil {
			printText(" bytes=")
			for _, b := range code {
				put("0123456789abcdef"[b>>4])
				put("0123456789abcdef"[b&15])
			}
		}
		put('\n')
		p.exitCode = 128
		return
	}
}

// One CPU, round-robin runnable threads. A timer preempts user mode
// and wakes the idle CPU to check blocked threads and the console.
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
				t.result(p.readConsole(t, t.x[1], t.x[2]))
			}
			if t.status != runnable && t.deadline != 0 {
				if now >= t.deadline {
					if t.status == waiting {
						t.result(timedOut)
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
		p.nextTimer = deadline
		armTimer(deadline)
		if ready >= 0 {
			p.current = ready
			return
		}
		idle()
	}
}

// Capture input even during guest startup. Ctrl-] always returns control
// to Capybara, independent of the line discipline in the Linux guest.
func (p *process) receive() {
	for {
		ch, ok := serialInput()
		if !ok {
			return
		}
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
