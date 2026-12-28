//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/usb"
)

// USB, SATA and SCSI slots are temporary handles for discovery and formatting.
// Prepared disks and external filesystems appear under /mnt.
type unit struct {
	unitSlot
	route      [len(guest.USBPath) + 35]byte
	routeSize  int
	sharedDisk           // without a device if there is no disk
	disk       unitDisk  // the same one
	whole      wholeDisk // and again, as the kernel cannot convert interfaces
	alias      [fs.MaxLabel]byte
	stick      usb.Disk // what it is for USB
	volume     fs.Volume
	store      volumeStore
	media      [mediaPerUnit]*external
	first      uint64 // sector of Capybara's part, behind boot files
	ready      bool   // somebody can use it
	main       bool   // it is the main disk, with the names of that
	reserved   bool   // it gets another format
	told       bool   // that it is gone or has a problem
}

// unitSlot stays when the disk goes.
type unitSlot struct {
	kind     *diskKind
	number   int     // for guest.WholeDisk
	label    [5]byte // like sata2
	labelEnd int
}

type unitDisk interface {
	block.Device
	Start() bool // returns false for one that needs more time, or never works
	Ready() bool
	Gone() bool
	Problem() string
	Model() []byte
	Narrow(first uint64)
	Close()
}

// diskKind is what a disk is connected to. Each has its own units, whose names
// are numbers for guest.WholeDisk.
type diskKind struct {
	name, title  string
	first, count int // units
	number       int // of the first one
}

const usbUnits = 4

var (
	usbDisks  = &diskKinds[0]
	sataDisks = &diskKinds[1]
	scsiDisks = &diskKinds[2]
	diskKinds = [...]diskKind{
		{"usb", "USB disk", 0, usbUnits, 1},
		{"sata", "SATA disk", usbUnits, sataUnits, 11},
		{"scsi", "SCSI disk", usbUnits + sataUnits, scsiUnits, 21},
	}
)

const maxUnits = usbUnits + sataUnits + scsiUnits

var (
	units    []unit // none without USB
	mainUnit = -1   // the one that is the main disk
)

func initUnits() {
	const size = uint64(maxUnits * unsafe.Sizeof(unit{}))
	memory := frames.Run(int((size + blockSize - 1) / blockSize))
	if memory == 0 {
		panicText("no memory")
	}
	b := physicalMemory(memory, size)
	clear(b)
	units = unsafe.Slice((*unit)(unsafe.Pointer(&b[0])), maxUnits)
	for i := range diskKinds {
		for slot := range diskKinds[i].count {
			kind := &diskKinds[i]
			u := &units[kind.first+slot]
			u.kind, u.number = kind, kind.number+slot
			u.labelEnd = copy(u.label[:], kind.name)
			if slot != 0 {
				u.labelEnd += decimal(u.label[u.labelEnd:], uint64(slot+1))
			}
		}
	}
}

// freeUnit returns one without a disk, or nil if all of the kind have one.
func freeUnit(kind *diskKind) *unit {
	for i := range kind.count {
		if u := &units[kind.first+i]; u.Device == nil {
			return u
		}
	}
	return nil
}

// findUnit returns the disk with a number from one on, if it can be used.
func findUnit(n int) *unit {
	for i := range units {
		if u := &units[i]; u.number == n && u.usable() {
			return u
		}
	}
	return nil
}

// A whole device can be selected by its temporary discovery slot or
// the location printed by disk. Never treat a missing port as a volume.
func wholeUnit(name []byte) (*unit, bool) {
	if n := guest.WholeDisk(name); n != 0 {
		return findUnit(n), true
	}
	if guest.USBRoute(name) == nil {
		return nil, false
	}
	var found *unit
	for i := range units {
		u := &units[i]
		if u.usable() && string(u.route[:u.routeSize]) == string(name) {
			if found != nil {
				return nil, true
			}
			found = u
		}
	}
	return found, true
}

// usable is false for the main disk, which has its own names.
func (u *unit) usable() bool { return u.ready && !u.disk.Gone() && !u.main }

// unitStarts tells whether a disk is there that may still become ready.
func unitStarts() bool {
	for i := range units {
		if u := &units[i]; u.Device != nil && !u.ready && u.disk.Problem() == "" && !u.disk.Gone() {
			return true
		}
	}
	return false
}

// isFixed is for a disk that is not on USB.
func (u *unit) isFixed() bool { return u.kind != usbDisks }

func (u *unit) name() []byte { return u.label[:u.labelEnd] }

// announce starts a message about the disk.
func (u *unit) announce(line *eventLine) {
	line.text(u.kind.title)
	line.text(" ")
	line.bytes(u.name())
	line.text(": ")
}

// findMain looks for a disk that can be the main one, among the units from one
// to another. That is the first of Capybara's that was not prepared to be next
// to another. Poll takes those that are new.
func findMain(from, to int, wait uint64, poll func()) bool {
	for start, ms := counter(), frequency()/1000; ; {
		poll()
		open := false
		for i := from; i < to; i++ {
			u := &units[i]
			switch {
			case u.Device == nil || u.disk.Problem() != "" || u.disk.Gone():
			case !u.disk.Start():
				open = true
			case u.volume.Found(u.Device) && !u.volume.Beside || u.skipBoot():
				mainUnit = i
				u.main, u.ready, drives.slow = true, true, true
				return true
			}
		}
		// Drives that turn take some seconds.
		if passed := counter() - start; passed > 15000*ms || passed > wait*ms && !open {
			return false
		}
		working()
		delayUS(10000)
	}
}

func (u *unit) setAlias() {
	clear(u.alias[:])
	if label := u.volume.Label(); len(label) != 0 {
		copy(u.alias[:], label)
	} else if u.volume.UUID.Valid() {
		copy(u.alias[:], "disk-")
		copy(u.alias[5:], u.volume.UUID[:8])
	}
}

func (u *unit) mountName() []byte {
	n := 0
	for n < len(u.alias) && u.alias[n] != 0 {
		n++
	}
	return u.alias[:n]
}

func storeOf(name []byte) (*volumeStore, []byte) {
	if len(name) == 0 {
		return store, nil
	} // volume format
	disk, vol := guest.SplitVolume(name)
	if vol == nil {
		return nil, nil
	}
	if len(disk) == 0 {
		return store, vol
	}
	s := mountedStore(disk)
	if s == store && guest.WholeDisk(vol) != 0 {
		return nil, nil
	}
	return s, vol
}

func volumeOf(path []byte) (*fs.Volume, []byte) {
	if len(path) != 0 && path[0] == '/' {
		return mountedPath(path)
	}
	return volume, path
}

// user returns a process that has the disk or one of its volumes.
func (u *unit) user() *process {
	for _, p := range processes {
		if p == nil {
			continue
		}
		for i := range p.volumes {
			if b := &p.binds[i]; b.n != 0 && b.id == u.volume.UUID {
				return p
			}
			if f := &p.volumes[i]; f.index != 0 && f.unit == u {
				return p
			}
		}
	}
	return nil
}

// transfer is for the guest that has the whole disk.
func (u *unit) transfer(offset uint64, b []byte, write bool) fs.Result {
	sector := offset / block.SectorSize
	if write && u.Write(sector, b) || !write && u.Read(sector, b) {
		return fs.OK
	}
	return fs.IOError
}

// pollUnits handles disk changes and reports whether to redraw the prompt.
func pollUnits() bool {
	news := false
	for i := range units {
		u := &units[i]
		if u.Device == nil {
			continue
		}
		problem := u.disk.Problem()
		if u.disk.Gone() && u.ready {
			problem = "it is gone"
			if u.main {
				problem = "it is gone. Connect it again and restart"
			}
		}
		switch {
		case problem != "" && !u.told:
			var line eventLine
			u.announce(&line)
			line.text(problem)
			line.text(".")
			line.warning = true
			line.diskNotice(true)
			news, u.told = true, true
		case u.disk.Ready() && !u.ready:
			if u.arrive() {
				news = true
			}
		}
		if u.disk.Gone() {
			u.leave()
		}
	}
	return news
}

// arrive has a look at a disk that is ready.
func (u *unit) arrive() bool {
	var line eventLine
	u.announce(&line)
	u.describe(&line)
	if u.volume.Found(u) || u.skipBoot() {
		line.text(", ")
		u.mount(&line)
	} else {
		if !u.isFixed() {
			u.reserved = true
			u.mountMedia(false, true)
			u.reserved = false
		}
		if u.media[0] != nil {
			u.ready = true // include this device in mount name conflict checks
			line.text(", ")
			u.mediaSummary(&line)
		} else {
			line.text(", not Capybara's, see disk")
			// A server can have another system next to Capybara for good.
			line.warning = !u.isFixed() || !volume.Mounted()
		}
	}
	u.ready = true
	return line.diskNotice(true)
}

// skipBoot is for a disk with the image of an SD card. Capybara's part is
// behind the boot files.
func (u *unit) skipBoot() bool {
	sector := diskBuffer()[:block.SectorSize]
	if !u.Read(0, sector) {
		return false
	}
	first := block.CardStart(sector)
	if first == 0 || first >= u.Sectors() {
		return false
	}
	u.first = first
	u.disk.Narrow(first)
	return true
}

func (u *unit) mount(line *eventLine) {
	u.store.unit = u
	if msg := u.store.mountFiles(&u.sharedDisk, &u.volume); msg != "" {
		line.text(msg)
		line.warning = true
		return
	}
	u.setAlias()
	line.filesystem(&u.volume)
	u.store.mount(line)
}

// leave forgets a disk that is gone, once nobody works with it any more. What
// guests had open is closed. It returns false until then.
func (u *unit) leave() bool {
	if u.busy || u.store.busy || u.main || u.reserved {
		return false
	}
	for closing := false; ; closing = true {
		for _, p := range processes {
			if p == nil {
				continue
			}
			for i := range p.volumes {
				f := &p.volumes[i]
				if f.index == 0 || f.unit != u {
					continue
				}
				if f.requests != 0 || f.held {
					return false
				}
				if closing {
					// This descriptor can still be in a Go file object. Never
					// reuse it for another transfer before the matching close.
					f.index, f.detached, f.copying = 0, true, false
				}
			}
		}
		if closing {
			break
		}
	}
	if u.volume.Mounted() {
		u.store.unmount()
	}
	u.releaseMedia()
	forgetUpdates(&u.sharedDisk)
	u.disk.Close()
	slot := u.unitSlot
	clear(bytesOf(uintptr(unsafe.Pointer(u)), unsafe.Sizeof(*u)))
	u.unitSlot = slot
	return true
}

// describe adds the size of the disk and what it says about itself.
func (u *unit) describe(line *eventLine) {
	line.number(u.Sectors() >> 11)
	line.text(" MiB")
	space, some := true, false // several count as one
	for _, ch := range u.disk.Model() {
		if ch != ' ' {
			if !some {
				line.text(", ")
			} else if space {
				line.text(" ")
			}
			if ch < 32 || ch >= 127 {
				ch = '?'
			}
			if line.n < len(line.data) {
				line.data[line.n] = ch
				line.n++
			}
			some = true
		}
		space = ch == ' '
	}
}

func listUnitVolumes() {
	for i := range units {
		if u := &units[i]; u.usable() && u.volume.Mounted() {
			var prefix [guest.MaxVolumePath]byte
			n := u.volumePrefix(prefix[:])
			if n == 0 {
				continue
			}
			u.store.Lock()
			u.store.list(prefix[:n])
			u.store.Unlock()
		}
	}
}
