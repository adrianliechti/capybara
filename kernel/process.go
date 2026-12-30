//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/terminal"
	"github.com/adrianliechti/capybara/internal/vm"
)

const trapSyscall = 8

const (
	unused = iota
	runnable
	sleeping
	waiting
	polling
	piping
	forkWait
	childWait
	signalWait
	suspending
	pollList
	selecting
	lockWait
	reading
	descriptorWait
	controlWait
	kvmWait
)

type thread struct {
	registers
	// Keep the status scanned by pipe users away from registers
	// written on every user/kernel transition on another CPU.
	threadSignals
	status                       int32
	running                      bool // on some CPU
	restoreMask                  bool
	tid, deadline, waitPID       uint64
	futex                        futexKey
	blocked                      *description
	source                       *description // input retained by a blocked transfer
	ioAddr, ioSize               uint64
	mask, alt, altSize, waitCall uint64
	threadClock
	waitSet, clearTID uint64
	lock              fs.RecordLock
}

// Native processes need one address space identifier each. Virtual machines
// and the shadow MMU have separate limits, see hyp_arm64.go and shadow.go.
const maxProcesses = 63
const maxThreads = 128

const consoleOutput = 16 << 10 // what attach repeats

// A process lives in a contiguous run of kernel pages behind the direct map.
type process struct {
	execing bool
	signals
	timers              [3]intervalTimer
	timerID, childTicks uint64
	poller
	processInfo
	app                    *application
	pid, parent, pgid, sid uint64
	jobEvent, deathSignal  uint64
	execed                 bool
	children               [maxProcesses]childStatus
	termSignal             uint64
	memory
	slot, cpu    int      // cpu is its home
	cpus         uint32   // one bit for each
	name         [48]byte // of the configuration, padded with zeros
	network      *netstack.Stack
	config       guest.Config
	text         [guest.MaxConfig]byte // what config refers to
	textSize     int
	truncated    bool
	temporary    bool                  // an unsaved Timmy run or project
	plan         [guest.MaxConfig]byte // a Compose project's resource requests
	stage        [guest.MaxServices]byte
	session      execSession
	binds        [guest.MaxDisks]binding
	volumes      [guest.MaxDisks]volumeFile
	threads      [maxThreads]thread
	waitID       [maxThreads]uint16 // futex tags to skip cold thread records
	partner      [maxThreads]uint64 // last TID each slot woke on a private futex
	threadEnd    int                // bound scheduler scans by the highest occupied slot
	current      int                // round-robin cursor, independent of directed handoffs
	exited       bool
	userStop     bool // explicit Ctrl-], distinct from a program exiting with 130
	host         *hostSession
	hostCwd      hostRef
	tool         bool // the shell waits for it
	inspect      bool // the local utility formatting a read-only status report
	admin        bool // the management service, or asks
	web          bool // the web console, which is admin too
	mole         bool // the connection to Mole, also admin
	cloud        bool // the setup of a server in a cloud, also admin
	asks         bool // for a password on the console
	silent       bool // ends without a message
	output       int
	saving       *fs.Volume // where the output goes, to a file
	exitCode     uint64
	hz           uint64
	started, ran uint64 // counter
	input        terminal.Input
	focus        bool // focus reporting requested before detaching
	window       [4]uint16
	ttyGroup     uint64
	log          [consoleOutput]byte
	diagnostics  consoleErrors
	logged       uint64
	guestPID     uint64 // guest being followed by a host launcher
	streaming    bool   // wait for the launcher to drain the console
	delivered    uint64
	loggedReturn bool
	history
}

const processPages = (int(unsafe.Sizeof(process{})) + pageMask) / pageSize

var _ [vm.BlockPages - processPages]byte

func newProcess() *process { return (*process)(kernelPages(processPages)) }

func (p *process) freeProcess() { freeKernelPages(unsafe.Pointer(p), processPages) }

var (
	processSlots [maxProcesses]*process
	processes    []*process // prefix through the highest occupied slot
	lastID       uint64
)

// Use the full table to allocate a slot or look one up by number. Keep
// scheduler and system-call scans short when only a few slots are in use.
func (p *process) install() {
	processSlots[p.slot] = p
	processes = processSlots[:max(len(processes), p.slot+1)]
}

func nextID() uint64 {
	lastID++
	return lastID
}

// activate gives the kernel access to a process's memory.
func (p *process) activate() {
	if c := thisCPU(); c.active != p {
		c.active = p
		switchAddressSpace(p.root | p.asid)
	}
}

func (p *process) deactivate() {
	thisCPU().active = nil
	switchAddressSpace(rootTable + kernelOffset)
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

func (p *process) native() bool { return string(p.config.Kind) == "native" }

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
	for processSlots[slot] != nil {
		if slot++; slot == maxProcesses {
			printText("Too many processes.\n")
			return nil
		}
	}
	p := newProcess()
	if p == nil {
		printText("Out of memory.\n")
		return nil
	}
	p.pid = nextID()
	p.pgid, p.sid = p.pid, p.pid
	p.inspect = string(cmd) == "inspect"
	p.asks = string(cmd) == "password" || string(cmd) == "wifi"
	p.web = string(cmd) == "web"
	p.mole = string(cmd) == "mole"
	p.cloud = string(cmd) == "cloud"
	p.slot, p.admin = slot, string(cmd) == "serve" || p.web || p.mole || p.asks || p.cloud
	p.tool = len(cmd) != 0 && !p.admin
	p.cpus = 1 // of the shell, for its own programs
	copy(p.name[:], name)
	p.network = &network
	p.textSize = copy(p.text[:], config)
	p.truncated = p.textSize != len(config)
	p.hz, p.started = frequency(), counter()
	p.install()
	// A direct run parses a private copy in place. Keep the original command
	// for the launcher. A file's contents can change while loading an image.
	p.temporary = name == nil && cmd == nil
	if !p.temporary {
		config = p.text[:p.textSize]
	}
	if msg := p.prepare(cmd, arg, config); msg != "" {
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
func (p *process) prepare(cmd, arg, raw []byte) string {
	if !p.initFiles() {
		return "Out of memory."
	}
	if p.truncated {
		return "configuration too long"
	}
	if p.temporary {
		if msg := p.config.ParseLaunch(p.text[:p.textSize]); msg != "" {
			return msg
		}
		if p.config.Project.Exec != nil {
			if problem := p.linkExec(); problem != "" {
				return problem
			}
		}
		if !p.nameContainer() {
			return "That name is already in use. Choose another with --name."
		}
	} else if msg := p.config.Parse(p.text[:p.textSize]); msg != "" {
		return msg
	}
	if !p.native() {
		p.config.ArgCount, p.config.EnvCount = 0, 0 // a container's, not the launcher's
	}
	if string(cmd) == "terminal" || string(cmd) == "script" {
		if !hasHostShell() || !p.initHost(string(cmd) == "terminal") {
			return "Unable to start the host shell."
		}
	}
	p.initConsole()
	if !p.tool && !p.admin {
		p.chooseCPUs(p.config.CPUs)
	}
	base, size, limit := kernelPhysical(elfBase), uint64(load32(bootGuestSize)), uint64(elfLimit-elfBase)
	if hasHostShell() {
		size = uint64(len(programs[0]))
	}
	switch {
	case p.hostShell():
		data := hostProgram([]byte("zsh"))
		if len(data) == 0 {
			return "Missing host shell."
		}
		base = uint64(uintptr(unsafe.Pointer(&data[0])) - directMap)
		size = uint64(len(data))
	case p.tool || p.admin:
		base, size, limit = kernelPhysical(toolBase), uint64(load32(bootToolSize)), bootInfo-toolBase
		if size == 0 {
			return "network utility is missing"
		}
	case p.config.Image != nil:
		if p.image = loadImage(p.config.Image); p.image == nil {
			return "Unable to load the image. See volume for those on the disk."
		}
		base, size, limit = p.image.addr, p.image.size, p.image.size
	case size == 0:
		return "This image has no guest. See volume for those on the disk."
	case p.config.Run != nil && !bundledGuest([]byte("timmy")):
		return "This image has no Timmy."
	case p.config.Kind != nil && !p.native() && !bundledGuest(p.config.Kind):
		return "This image has no guest of that name. See help."
	}
	if problem := p.resources(&p.config, 0); problem != "" {
		return problem
	}
	p.memory.account = p.app
	if size > limit || p.load(physicalMemory(base, size), p.slot, uint64(p.config.Memory)<<20+guestOverhead) != 0 {
		return "Invalid user program."
	}
	p.umask = 0022
	p.program = physicalMemory(base, size)
	p.programLen = copy(p.programPath[:], "/bin/")
	p.programLen += copy(p.programPath[p.programLen:], nameOf(&p.name))
	p.app.pathLen = copy(p.app.path[:], p.programPath[:p.programLen])
	p.app.program, p.app.image = p.program, p.image
	if p.image != nil {
		p.image.users++
	}
	if p.config.Files != nil && !p.mountFiles() {
		return "files needs an unused WFS2 or empty volume of 8 MiB to 256 GiB on the main disk."
	}
	switch p.loadInterpreter(&p.memory) {
	case 0:
	case noEntry:
		return "Missing ELF interpreter. Install it on the native files volume."
	case accessDenied:
		return "The ELF interpreter is not executable."
	case noMemory:
		return "Out of memory loading the ELF interpreter."
	default:
		return "Unable to load the ELF interpreter."
	}
	if msg := p.joinNetwork(); msg != "" {
		return msg
	}
	p.activate()
	if !p.mapVDSO() || !p.initialStack(cmd, arg, raw) {
		return "Unable to initialize user stack or VirtIO RNG."
	}
	return ""
}

func (p *process) resources(config *guest.Config, external uint64) string {
	if problem := p.checkPorts(config); problem != "" {
		return problem
	}
	// Validate ordinary shares first, before allocating any named disks.
	for i, name := range config.Disks[:config.DiskCount] {
		if m := config.Mounts[i]; m.Bind {
			if config.Image != nil || !p.binds[i].prepare(name, p.temporary) {
				return "A bind source must be an existing file or directory below a mounted disk."
			}
		}
	}
	// The same volume can be named by label, UUID, or a short name.
	// Resolve and check the entire plan before creating its first volume.
	var disks [guest.MaxDisks]diskRequest
	for i, name := range config.Disks[:config.DiskCount] {
		m := config.Mounts[i]
		if m.Bind {
			continue
		}
		d := &disks[i]
		whole := false
		d.unit, whole = wholeUnit(name)
		if !whole {
			d.store, d.name = storeOf(name)
		}
		count := 1
		for j := range i {
			prev := &disks[j]
			if d.unit != nil && d.unit == prev.unit ||
				d.store != nil && d.store == prev.store && string(d.name) == string(prev.name) {
				return "A disk of the configuration is there twice."
			}
			if prev.create && prev.store == d.store {
				count++
			}
		}
		if m.Target != nil {
			auto := p.temporary && external&(1<<i) == 0
			if problem := d.checkVolume(auto, count); problem != "" {
				return problem
			}
			if d.create {
				continue
			}
		}
		if problem := p.diskProblem(name); problem == busy {
			return "A disk of the configuration is in use."
		} else if problem != 0 {
			return "A disk of the configuration does not exist. See volume and disk."
		}
	}
	for i := range disks {
		if d := &disks[i]; d.create {
			d.store.Lock()
			c := thisCPU()
			c.away = true
			err := d.store.Create(d.name, fs.DiskVolume, defaultVolumeMiB<<20)
			c.away = false
			d.store.Unlock()
			if err != fs.OK {
				return err.String()
			}
		}
	}
	return ""
}

// remove releases everything that a process has.
func (p *process) remove() {
	if p.guestPID != 0 {
		if q := byPID(p.guestPID); q != nil {
			q.streaming = false // Ctrl-T, closed SSH channel or killed launcher
		}
	}
	if p.admin && !p.asks {
		p.stopShells()
	}
	if p.hostShell() && p.parent == 0 {
		p.closeFamily()
	}
	if (p.admin || p.hostSystem()) && updates.owner == p.pid {
		updates.job.Cancel()
		updates.owner = 0
	}
	if !p.tool && !p.asks && p.parent == 0 && !p.hostShell() {
		p.bury()
	}
	p.deactivate()
	p.evacuate()
	for _, q := range processes {
		if q != nil && q.parent == p.pid && q.deathSignal != 0 {
			q.queueSignal(nil, q.deathSignal, signalInfo{value: p.pid})
		}
	}
	for i := range p.volumes {
		f := &p.volumes[i]
		f.settle() // the shell may be cloning it
		f.abortCopy()
		if f.chunks != 0 {
			p.freeBlock(f.chunks)
			f.chunks = 0
		}
	}
	p.release()
	p.closeFiles(false)
	p.leaveNetwork()
	p.notifyParent()
	processSlots[p.slot] = nil
	for len(processes) != 0 && processes[len(processes)-1] == nil {
		processes = processes[:len(processes)-1]
	}
	if attached == p {
		attached = nil
	}
	p.freeProcess()
}

// step serves the devices and lets one thread of this CPU run, or sleeps
// until the next interrupt. The shell calls it whenever it waits.
func step() {
	c := thisCPU()
	parked := c.parked
	c.parked = false
	c.irqs &^= irqKick
	c.leave()
	if c.index == 0 && c.irqs&irqNetwork != 0 && link == &nic {
		nic.moderate()
	}
	serviceNetwork()
	if c.provoked != 0 {
		provoke(c.provoked)
	}
	if c.index == 0 {
		if pendingControl {
			serveControl()
		}
		superviseMachine()
		superviseServices()
		superviseGuests()
		superviseTime()
		superviseUpdate()
		serviceConsole()
	}
	now := counter()
	deadline := now + frequency()/100
	if store != nil && store.pending != nil && !store.busy {
		if now >= store.pending.deadline {
			store.Lock()
			store.Unlock()
			now = counter()
		} else {
			deadline = min(deadline, store.pending.deadline)
		}
	}
	if c.index == 0 {
		pollDevices(now, &deadline)
	}
	// Only the owning CPU completes waits. A wakeup can retry a disk
	// operation or release the last reference to an unlinked file. Both
	// may drop the kernel lock and let another CPU schedule a thread.
	for i, list := 1, processes; i <= len(list); i++ {
		p := list[(c.turn+i)%len(list)]
		if p == nil || p.cpu != int(c.index) || p.execing || p.stopped && !p.exited {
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
		p.ready(now, &deadline)
	}
	// A paced connection can need its next batch before the next
	// packet arrives. Leave the normal timer alone on idle links.
	if us := lan.SendDelay(); us != 0 {
		deadline = min(deadline, now+us*frequency()/1000000)
	}
	if c.index == 0 && nic.polling {
		deadline = min(deadline, now+frequency()/20000) // at most 50 us
	}
	c.nextTimer = deadline
	armTimer(deadline)
	// Hold the lock continuously from selection until run marks the
	// thread as running. Give each process a turn regardless of its size.
	for i, list := 1, processes; i <= len(list); i++ {
		p := list[(c.turn+i)%len(list)]
		if p == nil || p.execing || p.stopped || p.exited || !p.uses(c.index) {
			continue
		}
		if id := p.pick(); id >= 0 {
			c.turn = p.slot
			p.dispatch(c, id, now)
			return
		}
	}
	if c.index != 0 || !typed() {
		if parked && now-c.lastPark < frequency()/10000 {
			c.shortIdle()
			return
		}
		idle()
	}
}

// In a lone process, voluntary yields and futex waits can
// hand off directly to a runnable peer. Revisit devices and waiters
// after at most 48 turns. Stop starting turns after 64 us, on an
// interrupt or at the next timer, whichever comes first.
func (p *process) dispatch(c *processor, id int, now uint64) {
	limit := min(c.nextTimer, now+frequency()/15625)
	last := -1
	for turns := 1; id >= 0; turns++ {
		c.selected, c.preferred = id, -1
		t := &p.threads[id]
		start := counter()
		rotate := p.run(t)
		end := counter()
		p.accountTime(t, end-start)

		c.parked = false
		if t.status == waiting && p.cpus&(p.cpus-1) != 0 {
			c.parked = c.lastPark != 0 && end-c.lastPark < frequency()/10000
			c.lastPark = end
		}
		// If the waiter kept running, the old caller may need a CPU too.
		if last >= 0 && t.status != waiting && p.threads[last].status == runnable && !p.threads[last].running {
			p.share()
		}
		if !rotate || c.irqs != 0 || end >= limit || turns == 48 ||
			p.stopped || p.exited || p.execing || !p.uses(c.index) || p.pending.bits != 0 ||
			len(processes) != 1 || processes[0] != p {
			// We didn't give the wake its intended turn. Restore the
			// normal cross-CPU notification before rescheduling.
			if c.preferred >= 0 {
				p.share()
			}
			return
		}
		if c.preferred >= 0 {
			if u := &p.threads[c.preferred]; u.status != runnable || u.running {
				return
			}
			// Bound the caller's wait if its usual peer turns out to
			// be compute-bound. Never postpone an earlier deadline.
			if p.cpus&(p.cpus-1) != 0 {
				if bound := end + frequency()/1000; bound < c.nextTimer {
					c.nextTimer = bound
					armTimer(bound)
				}
			}
			last, id = id, c.preferred
			continue
		}
		// Return to the caller only if no other CPU took it.
		if last >= 0 && t.status == waiting {
			if u := &p.threads[last]; u.status == runnable && !u.running {
				id, last = last, -1
				continue
			}
		}
		last = -1
		id = p.pick()
	}
}

// ready wakes blocked threads and updates the next timer deadline.
func (p *process) ready(now uint64, deadline *uint64) {
	if timer := &p.timers[0]; timer.deadline != 0 {
		if timer.due(now) {
			p.queueSignal(nil, 14, signalInfo{code: 128})
		}
		if timer.deadline != 0 {
			*deadline = min(*deadline, timer.deadline)
		}
	}
	woken := 0
	for i := range p.threads[:p.threadEnd] {
		t := &p.threads[i]
		if t.running || t.status == unused || t.status == runnable || t.status == forkWait || t.status == controlWait {
			continue
		}
		if t.status == signalWait {
			if sig := p.takeWaitSignal(t); sig != 0 {
				t.result(sig)
				t.status = runnable
			}
		}
		if t.status != runnable && (p.pending.bits|t.pending.bits)&^t.mask != 0 {
			p.handleSignals(t)
			if p.exited || p.stopped {
				return
			}
		}
		p.wakePoll(t)
		if t.status == childWait {
			p.wakeChild(t)
		}
		if t.status == piping {
			p.wakePipe(t)
		}
		if t.status == descriptorWait {
			p.wakeIO(t, now)
		}
		if t.status == lockWait {
			p.wakeLock(t)
		}
		if t.status == reading {
			p.wakeConsole(t, now)
		}
		if t.status != runnable && t.deadline != 0 {
			if now >= t.deadline {
				if t.status == waiting {
					t.result(timedOut)
				} else if t.status == signalWait {
					t.result(again)
				} else if t.status == polling {
					p.dropFile(t.blocked)
					t.blocked = nil
				}
				t.status = runnable
			} else {
				*deadline = min(*deadline, t.deadline)
			}
		}
		if t.status == runnable {
			t.finishMask()
			woken++
		}
	}
	for ; woken > 1; woken-- {
		p.share() // this CPU takes one of them
	}
}

// pick returns the next thread that can run and does not already.
func (p *process) pick() int {
	for i, id := 0, p.current+1; i < p.threadEnd; i, id = i+1, id+1 {
		if id >= p.threadEnd {
			id = 0
		}
		if t := &p.threads[id]; t.status == runnable && !t.running {
			// Only an ordinary choice advances this cursor. Repeated
			// handoffs must not starve unrelated runnable threads.
			p.current = id
			return id
		}
	}
	return -1
}

// run lets the current thread go on until it blocks or its slice ends.
// It reports whether we may switch peers with the existing timer.
func (p *process) run(t *thread) (rotate bool) {
	p.activate()
	c := thisCPU()
	t.running = true
	faulted := false
	for c.yield = false; !c.yield && !p.exited && !p.execing && !p.stopped; {
		if (p.pending.bits|t.pending.bits)&^t.mask != 0 {
			p.handleSignals(t)
			if p.exited || p.stopped {
				break
			}
		}
		resume(&t.registers, t)
		if t.irq != 0 {
			finishIRQ()
			c.yield = !early(c.nextTimer)
			continue
		}
		if p.execing || p.exited {
			break
		}
		reason := t.trap()
		if reason == trapSyscall {
			faulted = false
			t.syscall, t.arg = t.x[8], t.x[0]
			n := t.syscallNumber()
			result := p.call(t, n)
			// A timed wait can hand off directly when the timer will
			// already bring us back in time. Notify the home CPU
			// of an earlier deadline below, as for any other wait.
			rotate = c.yield && (n == 124 || c.preferred >= 0 || n == 98 && t.status == waiting &&
				(t.deadline == 0 || t.deadline >= c.nextTimer))
			if (result == again || result == connectPending) && t.status == runnable {
				p.waitIO(t, n, result)
			}
			if t.status == runnable {
				t.finishMask()
			}
			if result == brokenPipe && t.pipeSignal(n) {
				p.queueSignal(t, sigPipe, signalInfo{value: p.pid})
			}
			t.result(result)
			passFrames()
			continue
		}
		if reason != 0 && (p.fault(t.far, reason) || t.pageAbort() && p.resolved(t.far, reason)) {
			// An isolated fault followed by a syscall rarely benefits from
			// shared access. Opt in after two faults, and stay opted in
			// if a queued writer just interrupted a shared attempt.
			c.parallel = c.parallel || faulted
			faulted = true
			continue
		}
		if reason == 0 && p.emulate(&t.registers) {
			continue
		}
		// A launcher can install handlers for faults in generated code.
		// Keep the kernel's diagnostics for accesses to privileged ranges
		// and for exhaustion of the application's physical memory budget.
		sig, info := t.faultSignal()
		if reason != 0 && p.space.Protection(t.far)&reason != 0 && p.mapping(t.far).pastEOF(t.far) {
			sig, info = sigBus, signalInfo{code: 2, value: t.far} // BUS_ADRERR
		}
		// A general protection fault on amd64 has no trustworthy CR2.
		protected := sig == sigSegv && (reason == 0 || t.far >= vm.Limit || t.far >= ram && t.far < vm.Base)
		if !protected && !p.outOfMemory() && p.actions[sig].handler > 1 && t.mask&sigbit(sig) == 0 {
			p.signalHandler(t, sig, info)
			continue
		}
		p.termSignal = sig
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
	return
}

func (p *process) outOfMemory() bool {
	return p.account.charged+blockSize > p.limit || frames.Free() < blockSize
}

func (p *process) crash(t *thread) {
	redirect = p
	if p.outOfMemory() {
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
	if p.parent != 0 {
		p.remove()
		return
	}
	if p.asks {
		p.asked()
		return
	}
	if p.cloud {
		p.joinedCloud()
		return
	}
	if p.mole {
		p.moleEnded()
		return
	}
	if p.hostShell() && attached == p {
		p.finishLocalShell()
		return
	}
	again := p.revive()
	if attached == p && !p.userStop {
		p.leaveScreen()
	}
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
	if p.admin || p.native() {
		printBytes(nameOf(&p.name))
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
	redrawPrompt()
}
