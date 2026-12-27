//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/recovery"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/update"
	"github.com/adrianliechti/capybara/internal/vm"
)

// Capybara replaces itself on the disk that it started from. The rules are in
// internal/update. The files and volumes can be on the same disk or on another.
const (
	bootSlot  = bootInfo + 52 // where this version is, zero if it came another way
	bootSum   = bootInfo + 56 // the checksum of what is there
	bootPlace = bootInfo + 60 // of the disk on a PC, see bootCandidate

	controlUpdateRecord = 6  // record, size -> bytes
	controlUpdateStep   = 10 // output, size -> bytes and command status
)

// version is from git. The linker sets it.
var version string

// A wholeDisk also gives access to what is in front of Capybara's part.
type wholeDisk interface {
	Size() uint64
	ReadOnly() bool
	Whole(sector uint64, data []byte, write bool) bool
	Flush() bool
}

// bootDisk is the one with the boot files, which can be in use for more.
type bootDisk struct {
	wholeDisk
	share *sharedDisk
}

func (d *bootDisk) Sectors() uint64 { return d.Size() }

func (d *bootDisk) Read(sector uint64, dst []byte) bool {
	d.share.begin()
	ok := d.Whole(sector, dst, false)
	d.share.end()
	return ok
}

func (d *bootDisk) Write(sector uint64, src []byte) bool {
	d.share.begin()
	ok := d.Whole(sector, src, true)
	d.share.end()
	return ok
}

func (d *bootDisk) Flush() bool {
	d.share.begin()
	ok := d.wholeDisk.Flush()
	d.share.end()
	return ok
}

var updates struct {
	disk    update.Disk
	job     update.Job
	owner   uint64 // PID of the service advancing a remote command, or zero
	dev     bootDisk
	alone   sharedDisk // for a disk that has nothing but the boot files
	memory  []byte
	trial   update.Trial
	missing string // what does not work yet
	settled bool   // it is known that this version is not on trial
	next    uint64
	try     uint32 // the slot that the coming start is to try
}

// bootUnit is for a USB or SATA disk that a machine can start from.
func bootUnit(i int) (wholeDisk, *sharedDisk) {
	if i >= len(units) {
		return nil, nil
	}
	u := &units[i]
	if u.Device == nil || !u.ready || u.disk.Gone() || u.reserved {
		return nil, nil
	}
	return u.whole(), u.share()
}

// share returns what the CPUs take turns with.
func (u *unit) share() *sharedDisk {
	if u.main {
		return &drives
	}
	return &u.sharedDisk
}

// shareOf does the same for a disk that is part of the machine.
func shareOf(d block.Device) *sharedDisk {
	if drives.Device == d {
		return &drives
	}
	return &updates.alone
}

func startedFrom() int { return int(load32(bootSlot)) }

// openUpdates finds the disk that the machine started from: the one that has
// this version where it should be. A Raspberry Pi that got it over USB can
// install one on its card. It returns a problem or nothing.
func openUpdates() string {
	const alien = "this machine did not start from a disk with two versions, so there is nothing to update"
	u, elsewhere := &updates, startedFrom() == 0
	if elsewhere && updateMachine != "pi" {
		return alien
	}
	if u.dev.wholeDisk != nil {
		return ""
	}
	if u.memory == nil {
		memory := frames.Block()
		if memory == 0 {
			return "not enough memory"
		}
		u.memory = physicalMemory(memory, update.Memory)
	}
	found := bootDisk{}
	for i := range bootCandidates {
		if u.dev.wholeDisk, u.dev.share = bootCandidate(i); u.dev.wholeDisk == nil {
			continue
		}
		if elsewhere && update.Takes(&u.dev, u.memory) || update.Boots(&u.dev, startedFrom(), load32(bootSum), u.memory) {
			if found.wholeDisk != nil {
				u.dev = bootDisk{}
				if elsewhere {
					return "two disks could have a new version. Remove one of them"
				}
				return "two disks have the version that runs, and nobody knows which one the machine started from"
			}
			found = u.dev
		}
	}
	u.dev = found
	if found.wholeDisk == nil && elsewhere {
		return alien
	}
	if found.wholeDisk == nil {
		return "the disk that the machine started from is not there"
	}
	problem := u.disk.Open(&u.dev, updateMachine, startedFrom(), u.memory)
	if problem != "" {
		u.dev = bootDisk{}
	}
	return problem
}

// forgetUpdates is for a USB disk that is gone. The next one is not the same.
func forgetUpdates(share *sharedDisk) {
	if updates.dev.share == share {
		updates.job.Cancel()
		updates.owner = 0
		updates.dev, updates.disk = bootDisk{}, update.Disk{}
	}
}

// onTrial tells whether this version may have to give way to the other one.
func onTrial() bool { return startedFrom() != 0 && !updates.settled }

// superviseUpdate decides about a version on trial. It runs in the main loop
// of CPU 0.
func superviseUpdate() {
	u, now := &updates, counter()
	if !onTrial() || capture.active || u.job.Op != 0 || now < u.next {
		return
	}
	u.next = now + frequency()
	d := &u.disk
	if problem := openUpdates(); problem != "" {
		// Only the last version knew whether this is a trial, if it does not
		// find the disk. It may be the disk's driver that does not work.
		u.missing = problem
		if u.trial.Look(false) == update.Fails {
			u.settled = true
			if lastEnd != recovery.Unknown && keeper.last.Try == uint32(startedFrom()) {
				tellUpdate("Capybara goes back to the version before, since ", problem)
				restartSoon()
			}
		}
		return
	}
	if !d.Tried() {
		u.settled = true
		if slot := d.State.Trial; slot != 0 {
			d.Drop(update.Why(&keeper.last, lastEnd, slot, byDog))
			tellTakenBack()
		}
		return
	}
	u.missing = notWorking()
	switch u.trial.Look(u.missing == "") {
	case update.Works:
		if d.Keep() == "" {
			u.settled = true
			var line eventLine
			line.text("Capybara works and stays at version ")
			line.text(version)
			line.text(".")
			line.record()
		}
	case update.Fails:
		u.settled = true
		if d.State.Trial == 0 {
			break // there is nothing better
		}
		var why update.Text
		why.AddText("it did not work within five minutes: ")
		why.AddText(u.missing)
		d.Drop(why)
		tellTakenBack()
		restartSoon()
	}
}

// notWorking tells what a machine that nobody can reach by hand still needs.
func notWorking() string {
	switch {
	case damagedPrograms:
		return "boot programs failed verification"
	case !volume.Mounted():
		return "no files and volumes"
	case volume.ReadOnly():
		return "the files are read-only"
	case !sshEnabled():
		return "" // nobody wants the rest
	case !network.Up():
		return "no network address"
	case !sshReady():
		return "SSH is not listening"
	}
	return ""
}

func tellUpdate(text, more string) {
	var line eventLine
	line.text(text)
	line.text(more)
	line.text(".")
	line.record()
	put('\n')
	printBytes(line.data[:line.n])
	put('\n')
	if greeted && attached == nil && foreground == nil {
		console.Redraw()
	}
}

func tellTakenBack() {
	var line eventLine
	line.takenBack()
	line.record()
	put('\n')
	printBytes(line.data[:line.n])
	put('\n')
	if greeted && attached == nil && foreground == nil {
		console.Redraw()
	}
}

func (line *eventLine) takenBack() {
	s := &updates.disk.State
	line.text("Version ")
	line.bytes(s.Failed.Bytes())
	line.text(" was taken back: ")
	line.bytes(s.Reason.Bytes())
}

func printTakenBack() {
	var line eventLine
	line.takenBack()
	printBytes(line.data[:line.n])
	put('\n')
}

// restartSoon leaves some time for an answer to get out.
func restartSoon() {
	powerWanted, powerAt = shell.Reboot, counter()+frequency()
}

// tryNext has a version that is to be tried start next, only once.
func tryNext() {
	if u := &updates; u.dev.wholeDisk != nil && u.disk.State.Trial != 0 && !u.disk.Tried() {
		u.try = uint32(u.disk.State.Trial)
	}
}

func updateCommand(args []byte) {
	op, extra := shell.Word(args)
	if len(extra) != 0 || len(op) != 0 && string(op) != "switch" && string(op) != "check" {
		commandError("usage: update [check|switch|--json]\n")
		return
	}
	switch string(op) {
	case "check":
		startUpdate(update.Check)
		return
	case "switch":
		startUpdate(update.Switch)
		return
	}
	problem, d := openUpdates(), &updates.disk
	if updates.job.Op != 0 {
		printText("busy     update in progress\n")
	}
	if staged() {
		printText("staged   /" + update.Package + " (update check to verify, reboot to install)\n")
	}
	printText("version  ")
	printText(version)
	if problem != "" {
		put('\n')
		printText(problem)
		put('\n')
		return
	}
	if startedFrom() == 0 {
		printText(", not from the disk, which starts ")
		printBytes(d.Slots[d.Running].Version())
	}
	printText(", in slot ")
	put(slotName(d.Running))
	if d.Tried() {
		printText(", on trial")
		if updates.missing != "" {
			printText(": ")
			printText(updates.missing)
		} else {
			printText(" for ")
			printNumber(uint64(updates.trial.Left()))
			printText(" s more")
		}
	}
	printText("\nother    ")
	if other := d.Other(); other.Size == 0 {
		printText("none")
	} else {
		printBytes(other.Version())
		if d.Tried() {
			printText(", which comes back unless this one works")
		} else {
			printText(", update switch goes there")
		}
	}
	put('\n')
	if len(d.State.Failed.Bytes()) != 0 {
		printTakenBack()
	}
}

func slotName(slot int) byte { return 'A' + byte(slot-update.A) }

func staged() bool {
	f, err := volume.Stat([]byte(update.Package))
	return err == fs.OK && !f.Directory
}

// Only an explicit reboot command can install a package. An automatic
// recovery, a trial reboot and update switch all bypass the inbox.
func preparePower(action shell.Action) bool {
	if updates.job.Op != 0 || powerAt != 0 {
		commandError("error: update or shutdown already in progress\n")
		return false
	}
	if action == shell.Reboot && staged() && !onTrial() {
		if legacyAccess() {
			updateError(update.Install, "review the pre-existing management files first. See ssh")
			return false
		}
		startUpdate(update.Install)
		return false // only a successful installation schedules the reboot
	}
	return true
}

func startUpdate(op update.Operation) {
	u := &updates
	if u.job.Op != 0 || powerAt != 0 {
		commandError("error: update or shutdown already in progress\n")
		return
	}
	problem := openUpdates()
	if problem == "" {
		problem = u.job.Start(&u.disk, volume, op)
	}
	if problem != "" {
		updateError(op, problem)
		return
	}
	if caller != nil {
		u.owner = caller.pid
		return // sshd continues the command between turns of the scheduler
	}
	for advanceUpdate() {
		step()
	}
}

func updateError(op update.Operation, problem string) {
	commandError("error: ")
	printText(problem)
	put('\n')
	if op == update.Install {
		printText("Reboot cancelled. Replace or remove /" + update.Package + " and try again.\n")
	}
}

// advanceUpdate does at most one chunk. Only the original command drives
// this job, even when another shell asks for status or issues a reboot.
func advanceUpdate() bool {
	j := &updates.job
	op := j.Op
	c := thisCPU()
	c.away = true
	more, problem := j.Step()
	c.away = false
	if more {
		return true
	}
	updates.owner = 0
	if problem != "" {
		updateError(op, problem)
		return false
	}
	if op == update.Switch {
		printText("Capybara starts again with version ")
		printBytes(j.Header.Version())
		printText(". It stays if it works for a minute.\n")
		restartSoon()
		return false
	}
	if op == update.Install {
		printText("Installed ")
		restartSoon()
	} else {
		printText("Verified ")
	}
	printBytes(j.Header.Version())
	printText(" for ")
	printBytes(j.Header.Machine())
	put('\n')
	return false
}

// updateRecord is for the management service. Texts end with zeros.
type updateRecord struct {
	slot, trial uint32
	left        uint32 // seconds that this version still has to work
	flags       uint32 // 1: staged file, 2: ongoing update
	machine     [8]byte
	version     [update.MaxVersion]byte
	other       [update.MaxVersion]byte
	failed      [80]byte // the version that was taken back last
	reason      [80]byte
	problem     [128]byte // why there are no updates, or what does not work yet
}

func (p *process) describeUpdate(addr, size uint64) uint64 {
	const room = uint64(unsafe.Sizeof(updateRecord{}))
	if size < room {
		return invalid
	}
	problem := openUpdates() // which may wait for the disk
	words := p.words(addr, room/8, vm.Write)
	if words == nil {
		return badAddress
	}
	r, d := (*updateRecord)(unsafe.Pointer(&words[0])), &updates.disk
	*r = updateRecord{slot: uint32(startedFrom())}
	if problem == "" {
		r.slot = uint32(d.Running)
	}
	if staged() {
		r.flags |= 1
	}
	if updates.job.Op != 0 {
		r.flags |= 2
	}
	copy(r.version[:], version)
	copy(r.problem[:], problem)
	if problem != "" {
		return room
	}
	copy(r.machine[:], updateMachine)
	r.trial = uint32(d.State.Trial)
	if d.Tried() {
		r.trial, r.left = r.slot, uint32(updates.trial.Left())
		copy(r.problem[:], updates.missing)
	}
	copy(r.other[:], d.Other().Version())
	copy(r.failed[:], d.State.Failed.Bytes())
	copy(r.reason[:], d.State.Reason.Bytes())
	return room
}
