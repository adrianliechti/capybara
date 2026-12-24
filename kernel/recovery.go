//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/recovery"
)

// A machine that nobody looks after has to go on by itself. After a crash the
// kernel leaves a record in memory and resets the machine, and the next start
// writes it to the disk, which a crashed kernel must not touch. The watchdog
// does the same for a kernel that hangs.
const (
	crashLog  = "crash.log"
	crashStop = "crash.stop" // after a crash, wait for somebody to look

	watchdogSeconds = 15 // the Pi's has 16 at most
	deafSeconds     = 10 // for a CPU that does not come back
	longestJob      = 600
)

// kept is what a reset leaves alone, at keptMemory.
type kept struct {
	now, last recovery.Record
}

var (
	keeper  *kept // nil before there is one
	tail    recovery.Tail
	dying   uint32 // the CPU that crashed, plus one
	twice   bool
	message uint64 // where its message starts in tail

	// How the run before this one ended, and how many crashes in a row there
	// were. After recovery.MaxRow of them, guests do not start by themselves.
	lastEnd  uint32
	crashRow uint32
	byDog    bool // the watchdog says that it was the one

	startedAt uint64 // in seconds of the counter
	stopped   bool   // by the file crash.stop
)

var watchdog struct {
	on    bool
	fed   uint64
	loop  uint64 // when CPU 0 was in its main loop
	next  uint64 // when it looks at the others
	turns [maxCPUs]uint32
	deaf  int // looks at a CPU that does not come back
}

// initRecovery finds out how the last run ended and starts a new record.
func initRecovery() {
	startedAt = system.nanoseconds(counter()) / 1e9
	byDog = watchdogFired()
	watchdog.loop = counter()
	watchdog.on = startWatchdog()
	k := (*kept)(unsafe.Pointer(direct(keptMemory())))
	if k.now.Valid() {
		k.last = k.now
		lastEnd, crashRow = k.now.State, k.now.Next()
	}
	keeper = k
	keep(recovery.Running)
}

// keep brings the record up to date.
func keep(state uint32) {
	if keeper == nil {
		return
	}
	r, now := &keeper.now, system.nanoseconds(counter())
	from := tail.Count
	if state == recovery.Crashed {
		from = message
	}
	r.State, r.Row = state, crashRow
	r.Ran, r.Time = now/1e9-startedAt, (now+system.wall)/1e9
	r.Slot, r.Try = load32(bootSlot), updates.try
	r.Take(&tail, from)
	r.Seal()
	writeBack(uintptr(unsafe.Pointer(r)), unsafe.Sizeof(*r))
}

// superviseMachine feeds the watchdog once a second. It runs in the main loop
// of CPU 0 and only does so if every other CPU had the kernel since the last
// time. All of them come by a hundred times a second, whatever they do.
func superviseMachine() {
	now := counter()
	watchdog.loop = now
	if now < watchdog.next {
		return
	}
	watchdog.next = now + frequency()
	for i := 1; i < cpuCount; i++ {
		// The disk's drivers give up by themselves, though not within a second.
		if c := cpus[i]; c.turns == watchdog.turns[i] && !c.away {
			// Count looks rather than time, which also goes on while a
			// hypervisor does not let any CPU run.
			if watchdog.deaf++; watchdog.deaf == deafSeconds {
				panicDeaf(i)
			}
			return
		}
	}
	for i, c := range cpus[:cpuCount] {
		watchdog.turns[i] = c.turns
	}
	watchdog.deaf = 0
	readStop()
	working()
	keep(recovery.Running)
}

// readStop looks for the file crash.stop. The table of files is in memory, so
// this is no work for the disk. A new version on trial does not wait for
// anybody, since the old one can go on.
func readStop() {
	if _, err := volume.Stat([]byte(crashStop)); (err == fs.OK && !onTrial()) == stopped {
		return
	}
	stopped = !stopped
	if stopped {
		stopWatchdog()
		watchdog.on = false
		coolFull()
	} else {
		watchdog.on = startWatchdog()
	}
}

// working says that a long job makes progress, for the CPU that does it and for
// CPU 0 if that waits. Nothing else shows meanwhile that CPU 0 is alive, so it
// does not count forever.
func working() {
	c := thisCPU()
	c.turns++
	if c.index == 0 {
		watchButton()
	}
	if c.index != 0 && !cpus[0].waits {
		return
	}
	if now := counter(); watchdog.on && now-watchdog.fed >= frequency()/2 && now-watchdog.loop < longestJob*frequency() {
		watchdog.fed = now
		feedWatchdog()
		cool()
	}
}

// startCrash stops the other CPUs and has everything go to the console.
func startCrash() {
	c := thisCPU()
	if dying == c.index+1 {
		// The crash has crashed, maybe while it kept the record.
		if !twice {
			twice = true
			keep(recovery.Crashed)
		}
		resetNow()
	}
	acquire(&crashTurn) // the first one is enough, and nobody gets it again
	dying = c.index + 1
	coolFull()
	redirect, capture.active = nil, false
	put('\n')
	message = tail.Count
}

var crashTurn struct{ next, serving uint32 }

// endCrash resets the machine after a pause, or stops it for good.
func endCrash() {
	keep(recovery.Crashed)
	if stopped {
		stay()
	}
	pause := uint64(5)
	if crashRow >= recovery.MaxRow {
		pause = 60 // not even a start without guests helped
	}
	printText("The machine starts again in ")
	printNumber(pause)
	printText(" s.\n")
	showConsole()
	for start := counter(); counter()-start < pause*frequency(); {
		if watchdog.on {
			feedWatchdog()
		}
		for wait := counter(); counter()-wait < frequency()/10; {
		}
	}
	power(systemReset)
}

// panicText ends this run rather than go on with broken memory state.
func panicText(s string) {
	startCrash()
	printText("Kernel panic: ")
	printText(s)
	put('\n')
	printCalls(framePointer())
	endCrash()
}

// panicDeaf is for another CPU, whose calls nobody knows.
func panicDeaf(cpu int) {
	startCrash()
	printText("Kernel panic: no sign of life from CPU ")
	printNumber(uint64(cpu))
	put('\n')
	endCrash()
}

func fault(code, pc, addr, extra, frame uint64) {
	startCrash()
	printText("Kernel exception")
	printException(code, pc, addr, extra)
	put('\n')
	printCalls(frame)
	endCrash()
}

func framePointer() uint64

// printCalls follows the frame pointers that Go's compiler maintains. go tool
// objdump shows what called at these addresses.
func printCalls(frame uint64) {
	low := uint64(uintptr(unsafe.Pointer(thisCPU())))
	printText("Calls from")
	for range 16 {
		if frame < low+stackLow || frame > low+stackSize-16 || frame&7 != 0 {
			break
		}
		f := (*[2]uint64)(unsafe.Pointer(uintptr(frame)))
		put(' ')
		printHex(f[1])
		if f[0] <= frame {
			break
		}
		frame = f[0]
	}
	put('\n')
}

// tellCrash shows how the last run ended, if nobody wanted that.
func tellCrash() {
	if lastEnd != recovery.Crashed && lastEnd != recovery.Running {
		return
	}
	r := &keeper.last
	put('\n')
	describeCrash()
	put('\n')
	printBytes(r.Text[r.Message:r.Size])
	if crashRow >= recovery.MaxRow {
		printText("This was crash ")
		printNumber(uint64(crashRow))
		printText(" in a row. Guests do not start by themselves until the next reboot.\n")
	}
}

// describeCrash prints one line about it.
func describeCrash() {
	r := &keeper.last
	if lastEnd == recovery.Crashed {
		printText("The kernel crashed on ")
	} else {
		printText("The kernel stopped without a message. It last ran on ")
	}
	printDate(r.Time)
	printText(" UTC, ")
	printSpan(r.Ran * 1e9)
	printText(" after its start")
	if r.Slot != 0 {
		printText(", in slot ")
		put(slotName(int(r.Slot)))
	}
	if lastEnd == recovery.Crashed {
		return
	}
	if byDog {
		printText(", and the watchdog reset the machine")
	} else {
		printText(". It hung, or somebody reset the machine")
	}
}

// saveCrash adds the last crash to the log on the disk.
func saveCrash() {
	if lastEnd != recovery.Crashed && lastEnd != recovery.Running || volume.ReadOnly() || !volume.Mounted() {
		return
	}
	r := &keeper.last
	capture.active, capture.size = true, 0
	printText(recovery.Mark)
	describeCrash()
	if crashRow > 1 {
		printText(", crash ")
		printNumber(uint64(crashRow))
		printText(" in a row")
	}
	printText(". The console before:\n")
	printBytes(r.Text[:r.Size])
	put('\n')
	capture.active = false
	old, err := volume.Read([]byte(crashLog))
	if err != fs.OK {
		old = nil
	}
	log := remote.output[capture.size:]
	n := recovery.Log(log, remote.output[:capture.size], old)
	if err := volume.Write([]byte(crashLog), log[:n], false); err != fs.OK {
		printText(crashLog + ": ")
		printError(err)
		return
	}
	printText("See the file " + crashLog + " for the output before that.\n")
}

const (
	provokePanic = iota + 1
	provokeException
	provokeHang
)

// crashCommand is for tests of all this, and not in the help. Whoever has the
// shell or the token of the management service can end the machine anyway.
func crashCommand(args []byte) {
	kind, number, extra, ok := words3(args)
	how := byte(0)
	switch string(kind) {
	case "panic":
		how = provokePanic
	case "exception":
		how = provokeException
	case "hang":
		how = provokeHang
	}
	cpu := parseNumber(number, maxCPUs)
	if ok && how != 0 && len(extra) == 0 && cpu < uint64(cpuCount) {
		cpus[cpu].provoked = how
		return
	}
	printText("usage: crash panic|exception|hang [CPU]\nwatchdog ")
	switch {
	case watchdog.on:
		printText("on")
	case stopped:
		printText("off, by the file " + crashStop)
	default:
		printText("missing on this machine")
	}
	printText(", crashes in a row ")
	printNumber(uint64(crashRow))
	put('\n')
}

// provoke runs in the main loop of the CPU that is to crash.
func provoke(how byte) {
	switch how {
	case provokePanic:
		panicText("the command crash wanted it")
	case provokeException:
		load32(8)
	}
	unlock()
	for {
	}
}
