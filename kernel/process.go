//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/netstack"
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
	status               int32
	running              bool // on some CPU
	tid, deadline, futex uint64
}

// maxProcesses bounds the address space identifiers in mmu_arm64.go.
const maxProcesses = 12

const (
	consoleInput  = 4096
	consoleOutput = 16 << 10 // what attach repeats
)

// A process lives in a block of its own, behind the direct map.
type process struct {
	poller
	processInfo
	memory
	slot, cpu    int      // cpu is its home
	cpus         uint32   // one bit for each
	name         [48]byte // of the configuration, padded with zeros
	network      *netstack.Stack
	config       guest.Config
	text         [guest.MaxConfig]byte // what config refers to
	textSize     int
	truncated    bool
	image        *guestImage // nil if the boot loader supplied it
	volumes      [guest.MaxDisks]volumeFile
	threads      [32]thread
	tid          uint64
	current      int // thread that ran last
	exited       bool
	tool         bool // the shell waits for it
	admin        bool // the management service, or asks
	asks         bool // the password on the console
	silent       bool // ends without a message
	output       int
	saving       *fs.Volume // where the output goes, to a file
	exitCode     uint64
	hz           uint64
	started, ran uint64 // counter
	input        [consoleInput]byte
	head, tail   uint64
	log          [consoleOutput]byte
	logged       uint64
	loggedReturn bool
	history
}

var _ [blockSize - unsafe.Sizeof(process{})]byte

var (
	processes [maxProcesses]*process
)

// activate gives the kernel access to a process's memory.
func (p *process) activate() {
	if c := thisCPU(); c.active != p {
		c.active = p
		switchAddressSpace(p.root | p.asid)
	}
}

func (p *process) deactivate() {
	thisCPU().active = nil
	switchAddressSpace(rootTable)
}

var goProcs = [maxCPUs + 1]string{
	1: "GOMAXPROCS=1", 2: "GOMAXPROCS=2", 3: "GOMAXPROCS=3", 4: "GOMAXPROCS=4",
	5: "GOMAXPROCS=5", 6: "GOMAXPROCS=6", 7: "GOMAXPROCS=7", 8: "GOMAXPROCS=8",
}

func (p *process) cpuTotal() int {
	n := 0
	for i := range uint32(maxCPUs) {
		if p.uses(i) {
			n++
		}
	}
	return n
}

func (p *process) initialStack(cmd, arg []byte) bool {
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
	// Three arguments for either executable. The shell provides one
	// bounded argument to the network tool without shell expansion.
	at := 1024
	if p.tool || p.admin {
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
	// Without an address yet, a guest gets on the network later.
	networking := "CAPYBARA_NETWORK=off"
	if link != nil {
		networking = "CAPYBARA_NETWORK=on"
	}
	words[5] = base + uint64(at)
	at += copy(b[at:], guest.ConfigVariable+"=")
	at += copy(b[at:], p.text[:p.textSize]) + 1
	for i, arg := range [...]string{
		networking, goProcs[min(p.cpuTotal(), maxCPUs)],
		"GODEBUG=asyncpreemptoff=1,containermaxprocs=0,updatemaxprocs=0",
	} {
		words[i+6] = base + uint64(at)
		at += copy(b[at:], arg) + 1
	}
	caps, caps2 := hwcap()
	p.auxv = [14]uint64{
		6, vm.Page, // AT_PAGESZ
		16, caps, // AT_HWCAP
		26, caps2, // AT_HWCAP2
		25, base + 512, // AT_RANDOM
		9, p.exe.Entry, // AT_ENTRY
		33, vdso, // AT_SYSINFO_EHDR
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

// A guest takes its own memory, that of its Linux programs' translations
// and the launcher's. The limit keeps one from starving the others.
const guestOverhead = 512 << 20

// launch loads a user program: the network utility for a command, or else a
// guest. It runs once the scheduler gets to it.
func launch(name, config, cmd, arg []byte) *process {
	slot := 0
	for processes[slot] != nil {
		if slot++; slot == maxProcesses {
			printText("Too many processes.\n")
			return nil
		}
	}
	block := uintptr(frames.Block())
	if block == 0 {
		printText("Out of memory.\n")
		return nil
	}
	p := (*process)(unsafe.Pointer(direct(block)))
	for at := uintptr(0); at < unsafe.Sizeof(*p); at += pageSize {
		zeroPage(direct(block) + at)
	}
	p.asks = string(cmd) == "password"
	p.slot, p.admin = slot, string(cmd) == "serve" || p.asks
	p.tool = len(cmd) != 0 && !p.admin
	p.cpus = 1 // of the shell, for its own programs
	copy(p.name[:], name)
	p.network = &network
	p.textSize = copy(p.text[:], config)
	p.truncated = p.textSize != len(config)
	p.hz, p.started = frequency(), counter()
	processes[slot] = p
	if msg := p.prepare(cmd, arg); msg != "" {
		printText(msg)
		put('\n')
		p.remove()
		return nil
	}
	if p.cpu != 0 {
		// This CPU has used the address space for the last time.
		p.deactivate()
		invalidateSpace(p.asid)
		p.kick()
	}
	return p
}

// prepare returns what went wrong, or nothing.
func (p *process) prepare(cmd, arg []byte) string {
	if msg := p.config.Parse(p.text[:p.textSize]); msg != "" {
		return msg
	}
	if p.truncated {
		return "configuration too long"
	}
	if !p.tool && !p.admin {
		p.chooseCPUs(p.config.CPUs)
	}
	base, size, limit := uint64(elfBase), uint64(load32(bootGuestSize)), uint64(elfLimit-elfBase)
	switch {
	case p.tool || p.admin:
		base, size, limit = toolBase, uint64(load32(bootToolSize)), bootInfo-toolBase
		if size == 0 {
			return "network utility is missing"
		}
	case p.config.Image != nil:
		if p.image = loadImage(p.config.Image); p.image == nil {
			return "Unable to load the image. See volume for those on the disk."
		}
		base, size, limit = p.image.addr, p.image.size, p.image.size
	case string(p.config.Kind) == "debian" && bundledGuest() != "debian":
		return "This image has no Debian."
	case size == 0:
		return "This image has no guest. See volume for those on the disk."
	}
	for _, name := range p.config.Disks[:p.config.DiskCount] {
		if problem := diskProblem(name); problem == busy {
			return "A disk of the configuration is in use."
		} else if problem != 0 {
			return "A disk of the configuration does not exist. See volume and disk."
		}
	}
	if size > limit || !p.load(physicalMemory(base, size), p.slot, uint64(p.config.Memory)<<20+guestOverhead) {
		return "Invalid user program."
	}
	if msg := p.joinNetwork(); msg != "" {
		return msg
	}
	p.activate()
	if !p.mapVDSO() || !p.initialStack(cmd, arg) {
		return "Unable to initialize user stack or VirtIO RNG."
	}
	return ""
}

// remove releases everything that a process has.
func (p *process) remove() {
	if !p.tool && !p.asks {
		p.bury()
	}
	p.deactivate()
	p.evacuate()
	p.leaveNetwork() // now that no thread can open another socket
	for i := range p.volumes {
		f := &p.volumes[i]
		f.settle() // the shell may be cloning it
		if f.chunks != 0 {
			p.freeBlock(f.chunks)
			f.chunks = 0
		}
	}
	p.release()
	if p.image != nil {
		p.image.release()
	}
	processes[p.slot] = nil
	if attached == p {
		attached = nil
	}
	if !frames.ReleaseBlock(uint64(uintptr(unsafe.Pointer(p)) - directMap)) {
		panicText("released a process that is not in use")
	}
}

// step serves the devices and lets one thread of this CPU run, or sleeps
// until the next interrupt. The shell calls it whenever it waits.
func step() {
	c := thisCPU()
	c.irqs &^= irqKick
	c.leave()
	serviceNetwork()
	if c.provoked != 0 {
		provoke(c.provoked)
	}
	if c.index == 0 {
		superviseMachine()
		superviseAPI()
		superviseGuests()
		superviseTime()
		superviseUpdate()
		serviceConsole()
	}
	now := counter()
	deadline := now + frequency()/100
	if c.index == 0 {
		pollDevices(now, &deadline)
	}
	var next *process
	for i := 1; i <= maxProcesses; i++ {
		p := processes[(c.turn+i)%maxProcesses]
		if p == nil || !p.uses(c.index) {
			continue
		}
		if p.cpu != int(c.index) {
			if !p.exited && next == nil {
				if id := p.pick(); id >= 0 {
					next, p.current = p, id
				}
			}
			continue
		}
		if p.exited {
			switch {
			case p.silent:
				p.remove()
				return
			case !p.tool:
				p.finish()
				return
			}
			continue
		}
		if ready := p.ready(now, &deadline); ready >= 0 && next == nil {
			next, p.current = p, ready
		}
	}
	c.nextTimer = deadline
	armTimer(deadline)
	if next != nil {
		c.turn = next.slot
		next.run()
		next.ran += counter() - now
	} else if c.index != 0 || !typed() {
		idle()
	}
}

// ready wakes blocked threads and picks the next one, or returns -1. Every
// process gets its turn, whatever the number of its threads.
func (p *process) ready(now uint64, deadline *uint64) int {
	woken := 0
	for i := range p.threads {
		t := &p.threads[i]
		if t.status == unused || t.status == runnable {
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
				*deadline = min(*deadline, t.deadline)
			}
		}
		if t.status == runnable {
			woken++
		}
	}
	for ; woken > 1; woken-- {
		p.share() // this CPU takes one of them
	}
	return p.pick()
}

// pick returns the next thread that can run and does not already.
func (p *process) pick() int {
	for i := 1; i <= len(p.threads); i++ {
		id := (p.current + i) % len(p.threads)
		if t := &p.threads[id]; t.status == runnable && !t.running {
			return id
		}
	}
	return -1
}

// run lets the current thread go on until it blocks or its slice ends.
func (p *process) run() {
	p.activate()
	c, t := thisCPU(), &p.threads[p.current]
	t.running = true
	for c.yield = false; !c.yield && !p.exited; {
		resume(&t.registers)
		if t.irq != 0 {
			finishIRQ()
			c.yield = !early(c.nextTimer)
			continue
		}
		reason := t.trap()
		if reason == trapSyscall {
			t.result(p.call(t))
			passFrames()
			continue
		}
		if reason != 0 && (p.fault(t.far, reason) || t.pageAbort() && p.resolved(t.far, reason)) {
			continue
		}
		p.crash(t)
	}
	t.running = false
	if p.cpu == int(c.index) {
		return
	}
	// The home sees that the process ended, or when to wake the thread.
	if p.exited || t.status != runnable && t.deadline != 0 && t.deadline < cpus[p.cpu].nextTimer {
		p.kick()
	}
}

func (p *process) crash(t *thread) {
	redirect = p
	if p.used+blockSize > p.limit || frames.Free() < blockSize {
		printText("\nOut of memory")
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
	redirect = nil
	p.exited, p.exitCode = true, endedKilled
}

// finish reports the end of a guest on the console.
func (p *process) finish() {
	if p.asks {
		p.asked()
		return
	}
	again := p.revive()
	if attached == nil {
		put('\n')
	}
	if attached != nil && attached != p {
		p.remove() // do not disturb the guest that has the console
		return
	}
	if attached == nil {
		printText("Process ")
		printNumber(uint64(p.slot + 1))
		printText(": ")
	}
	if p.admin {
		printText("api")
	} else {
		printText("Roomette")
	}
	printText(" exited with status ")
	printNumber(p.exitCode)
	put('\n')
	p.shadow.report()
	if again != nil {
		printBytes(nameOf(&p.name))
		put(' ')
		again.printPlan()
		printText(".\n")
	}
	p.remove()
	if again == nil || !again.attach {
		console.Redraw()
	}
}

func (p *process) readConsole(t *thread, addr, count uint64) uint64 {
	if count == 0 {
		return 0
	}
	if p.head == p.tail {
		t.status, t.deadline = reading, 0
		thisCPU().yield = true
		return 0
	}
	n := min(count, p.tail-p.head)
	p.activate()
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
