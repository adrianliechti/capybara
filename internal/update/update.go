package update

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/recovery"
)

// Memory is what a Disk needs for its work.
const Memory = block.MaxTransfer + HeadSectors*block.SectorSize

const ioError = "the disk with the boot files returned an error"

// Disk is the one that the machine started from.
type Disk struct {
	State   State // without a slot to start if the sector is damaged
	Running int   // the slot of the version that runs
	Slots   [B + 1]Header

	dev     block.Device // from its first sector on
	machine string
	buffer  []byte
	head    []byte // of the version that arrives, for the end

	next Header // of the version that arrives, or zero
	got  uint64
}

// Takes tells whether a disk has room for two versions. The buffer has room for
// a sector.
func Takes(dev block.Device, buffer []byte) bool {
	sector := buffer[:block.SectorSize]
	return dev.Sectors() > DataStart && dev.Read(0, sector) && block.CardStart(sector) == DataStart
}

// Boots tells whether a disk is the one that has a version with this checksum
// in a slot.
func Boots(dev block.Device, slot int, sum uint32, buffer []byte) bool {
	sector := buffer[:block.SectorSize]
	var h Header
	return (slot == A || slot == B) && Takes(dev, buffer) &&
		dev.Read(start(slot)+HeaderSector, sector) && h.Read(sector) && h.Sum == sum
}

// Open has a look at the disk, and returns what is wrong with it or nothing.
// Without a slot, the version that runs is not on the disk. The one that starts
// from there by itself then has the part of the one that runs.
func (d *Disk) Open(dev block.Device, machine string, running int, memory []byte) string {
	*d = Disk{Running: running, dev: dev, machine: machine, buffer: memory[:block.MaxTransfer], head: memory[block.MaxTransfer:Memory]}
	sector := d.buffer[:block.SectorSize]
	if !dev.Read(RootSector, sector) {
		return ioError
	}
	// Another computer can have moved the file.
	found := false
	for ; len(sector) != 0; sector = sector[32:] {
		found = found || string(sector[:11]) == "AUTOBOOTTXT" && sector[20] == 0 && sector[21] == 0 &&
			sector[26] == StateSector-RootSector+2 && sector[27] == 0 && get32(sector[28:]) == block.SectorSize
	}
	if !found {
		return "another computer has changed the file autoboot.txt"
	}
	sector = d.buffer[:block.SectorSize]
	if !dev.Read(StateSector, sector) {
		return ioError
	}
	d.State.Decode(sector)
	if running == 0 {
		d.Running, d.State.Trial = d.State.Start, 0
		if d.Running == 0 {
			return "the disk does not tell which version starts"
		}
	}
	for slot := A; slot <= B; slot++ {
		if !dev.Read(start(slot)+HeaderSector, sector) {
			return ioError
		}
		if !d.Slots[slot].Read(sector) {
			d.Slots[slot] = Header{}
		}
	}
	return ""
}

// Tried tells whether the version that runs is not yet the one that starts by
// itself. That is one that has been installed, or the other one if the usual
// one did not start any more.
func (d *Disk) Tried() bool { return d.State.Start != d.Running }

// Other is the version that does not run, without a size if there is none.
func (d *Disk) Other() *Header { return &d.Slots[other(d.Running)] }

// Begin prepares the other slot for a version whose header this is. Nothing
// starts from there until all has arrived.
func (d *Disk) Begin(sector []byte) string {
	d.next = Header{}
	var h Header
	switch {
	case !h.Read(sector):
		return "this is no update, or it is damaged"
	case string(h.Machine()) != d.machine:
		return "this update is for another kind of machine"
	case d.State.Trial != 0 && !d.Tried():
		return "the machine is about to start the other version"
	case d.Tried():
		return "the version that runs is still on trial, and the other one is its way back"
	}
	slot := other(d.Running)
	clear(d.head)
	if !d.dev.Write(start(slot), d.head) || !d.dev.Flush() {
		return ioError
	}
	d.Slots[slot] = Header{}
	d.next, d.got = h, 0
	return ""
}

// Write takes the next part, of whole sectors, and may change it.
func (d *Disk) Write(at uint64, part []byte) string {
	if d.next.Size == 0 || at != d.got || at+uint64(len(part)) > d.next.Size || !block.Valid(SlotSectors, at/block.SectorSize, len(part)) {
		return "this part of an update does not belong here"
	}
	slot := other(d.Running)
	d.next.stamp(part, at, slot)
	d.got += uint64(len(part))
	if at < uint64(len(d.head)) {
		n := copy(d.head[at:], part)
		at, part = at+uint64(n), part[n:]
	}
	if len(part) != 0 && !d.dev.Write(start(slot)+at/block.SectorSize, part) {
		d.next = Header{}
		return ioError
	}
	return ""
}

// Finish reads back what the disk has and compares the checksum. Only then the
// slot gets its start with the header, and the next start tries it.
func (d *Disk) Finish() string {
	h, slot := d.next, other(d.Running)
	d.next = Header{}
	switch {
	case h.Size == 0:
		return "no update has arrived"
	case d.got != h.Size:
		return "the update is incomplete"
	case !d.dev.Flush():
		return ioError
	}
	if problem := d.check(&h, slot, d.head); problem != "" {
		return problem
	}
	const at = HeaderSector * block.SectorSize
	clear(d.head[at:][:block.SectorSize])
	if !d.dev.Write(start(slot), d.head) || !d.dev.Flush() {
		return ioError
	}
	h.write(d.head[at:][:block.SectorSize])
	if !d.replace(start(slot)+HeaderSector, d.head[at:][:block.SectorSize]) {
		return ioError
	}
	d.Slots[slot] = h
	return d.try(slot)
}

// check compares a slot with its header. Its first sectors can be in memory.
func (d *Disk) check(h *Header, slot int, head []byte) string {
	sum := uint32(0)
	for at := uint64(0); at < h.Size; {
		part := d.buffer[:min(uint64(len(d.buffer)), h.Size-at)]
		if at < uint64(len(head)) {
			part = part[:copy(part, head[at:])]
		} else if !d.dev.Read(start(slot)+at/block.SectorSize, part) {
			return ioError
		}
		sum = h.add(sum, at, part)
		at += uint64(len(part))
	}
	if sum != h.Sum {
		return "the checksum is wrong, the version is damaged"
	}
	return ""
}

// Switch has the next start try the other version, once.
func (d *Disk) Switch() string {
	h, slot := d.Other(), other(d.Running)
	switch {
	case h.Size == 0:
		return "there is no other version"
	case d.Tried():
		return "the version that runs is still on trial. It gives way with the next reboot"
	}
	if problem := d.check(h, slot, nil); problem != "" {
		return problem
	}
	return d.try(slot)
}

func (d *Disk) try(slot int) string {
	return d.decide(State{Start: d.Running, Once: slot, Trial: slot})
}

// Keep has the version that runs start from now on.
func (d *Disk) Keep() string {
	s := State{Start: d.Running}
	if old := d.State.Start; old != 0 && old != d.Running && d.State.Trial == 0 {
		s.Failed.Add(d.Slots[old].Version())
		s.Reason.AddText("it did not start any more")
	}
	return d.decide(s)
}

// Drop ends the trial of a version. It has failed, or gives up by itself.
func (d *Disk) Drop(why Text) string {
	s := State{Start: d.State.Start, Reason: why}
	s.Failed.Add(d.Slots[d.State.Trial].Version())
	if s.Failed.n == 0 {
		s.Failed.AddText("a version")
	}
	return d.decide(s)
}

// decide is one write, so a loss of power leaves the old or the new state.
func (d *Disk) decide(s State) string {
	sector := d.head[:block.SectorSize]
	s.Encode(sector)
	if !d.replace(StateSector, sector) {
		return ioError
	}
	d.State = s
	return ""
}

func (d *Disk) replace(at uint64, sector []byte) bool {
	back := d.buffer[:block.SectorSize]
	return d.dev.Write(at, sector) && d.dev.Flush() && d.dev.Read(at, back) && string(back) == string(sector)
}

// Why explains to the old version that the trial of the new one failed. The
// record of the last run is what the memory kept, if the reset left it alone.
func Why(last *recovery.Record, end uint32, trial int, byDog bool) (why Text) {
	switch {
	case end == recovery.Unknown:
		why.AddText("the power was lost, or it did not get as far as its kernel")
	case last.Slot != uint32(trial) && last.Try != uint32(trial):
		why.AddText("the machine restarted before it could try it")
	case last.Slot != uint32(trial):
		why.AddText("it did not get as far as its kernel")
	case end == recovery.Crashed:
		why.AddText("it crashed. ")
		why.Add(last.Text[last.Message:last.Size])
	case end == recovery.Running && byDog:
		why.AddText("it hung, and the watchdog reset the machine")
	case end == recovery.Running:
		why.AddText("it hung, or somebody reset the machine")
	default:
		why.AddText("the machine was restarted or switched off during the trial")
	}
	return why
}

// A trial is over when the version has worked for a minute, or when it has not
// managed to do so within five.
const (
	Enough  = 60
	Longest = 300
)

const (
	Wait = iota
	Works
	Fails
)

type Trial struct{ looks, good int }

// Look is for once a second. It counts looks rather than time, so a long
// command in the shell does not end a trial.
func (t *Trial) Look(works bool) int {
	t.looks++
	if t.good++; !works {
		t.good = 0
	}
	switch {
	case t.looks > Longest:
		return Fails // also if the disk does not take that it works
	case t.good >= Enough:
		return Works
	}
	return Wait
}

// Left is how many seconds it still has to work.
func (t *Trial) Left() int { return max(Enough-t.good, 0) }
