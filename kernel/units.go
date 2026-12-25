//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/usb"
)

// A unit is a USB or SATA disk, usb or usb2 or sata and so on, which can come and
// go at any time. One that Capybara has prepared has files and volumes like the main
// disk, whose names start with that of the unit: usb:dir/name for a file and
// usb:name for a volume. Any other stays as it is, and one guest can have all
// of it.
type unit struct {
	sharedDisk          // without a device if there is no disk
	disk       unitDisk // the same one
	stick      usb.Disk // what it is for USB
	volume     fs.Volume
	store      volumeStore
	first      uint64 // sector of Capybara's part, behind boot files
	ready      bool   // somebody can use it
	main       bool   // it is the main disk, with the names of that
	reserved   bool   // it gets another format
	told       bool   // that it is gone or has a problem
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

const usbUnits = 4 // the others are for SATA

var (
	units    []unit // none without USB
	mainUnit = -1   // the one that is the main disk
)

var _ [blockSize - maxUnits*unsafe.Sizeof(unit{})]byte

func initUnits() {
	memory := frames.Block()
	if memory == 0 {
		panicText("no memory")
	}
	b := physicalMemory(memory, blockSize)
	clear(b)
	units = unsafe.Slice((*unit)(unsafe.Pointer(&b[0])), maxUnits)
}

// findUnit returns the disk with a number from one on, if it can be used.
func findUnit(n int) *unit {
	i := n - 1
	if n > 10 {
		i += usbUnits - 10
	} else if n > usbUnits {
		return nil
	}
	if i < 0 || i >= len(units) {
		return nil
	}
	if u := &units[i]; u.usable() {
		return u
	}
	return nil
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

func (u *unit) name() []byte {
	const names = "usb  usb2 usb3 usb4 sata sata2sata3sata4sata5"
	i := (uintptr(unsafe.Pointer(u)) - uintptr(unsafe.Pointer(&units[0]))) / unsafe.Sizeof(*u)
	n := 5
	for names[5*int(i)+n-1] == ' ' {
		n--
	}
	return unsafe.Slice(unsafe.StringData(names[5*i:]), n)
}

func (u *unit) isSATA() bool { return u.name()[0] == 's' }

// announce starts a message about the disk.
func (u *unit) announce() {
	if u.isSATA() {
		printText("\nSATA disk ")
	} else {
		printText("\nUSB disk ")
	}
	printBytes(u.name())
	printText(": ")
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

// splitName divides usb:rest, and returns no unit for another name. A name
// with a disk that is not there, or not Capybara's, is not good.
func splitName(name []byte) (u *unit, rest []byte, good bool) {
	for i, ch := range name {
		if ch == '/' {
			break
		}
		if ch == ':' {
			u = findUnit(guest.WholeDisk(name[:i]))
			return u, name[i+1:], u != nil && u.volume.Mounted() && !u.reserved
		}
	}
	return nil, name, true
}

// storeOf returns where a volume is, and its name there. The store is nil if
// the name is that of a whole disk, or of none.
func storeOf(name []byte) (*volumeStore, []byte) {
	u, rest, good := splitName(name)
	switch {
	case !good || guest.WholeDisk(name) != 0:
		return nil, nil
	case u != nil:
		return &u.store, rest
	}
	return &store, name
}

// volumeOf does the same for a file.
func volumeOf(path []byte) (*fs.Volume, []byte) {
	if len(path) >= 5 && string(path[:5]) == "/mnt/" {
		return mountedPath(path[5:])
	}
	u, rest, good := splitName(path)
	switch {
	case !good:
		return nil, nil
	case u != nil:
		return &u.volume, rest
	}
	return &volume, path
}

// user returns a process that has the disk or one of its volumes.
func (u *unit) user() *process {
	for _, p := range processes {
		if p == nil {
			continue
		}
		for i := range p.volumes {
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

// pollUnits deals with what came and went, and tells whether there was
// anything.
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
			u.announce()
			printText(problem)
			printText(".\n")
			news, u.told = true, true
		case u.disk.Ready() && !u.ready:
			u.arrive()
			news = true
		}
		if u.disk.Gone() {
			u.leave()
		}
	}
	return news
}

// arrive has a look at a disk that is ready.
func (u *unit) arrive() {
	u.announce()
	u.describe()
	if u.volume.Found(u) || u.skipBoot() {
		printText(", ")
		u.mount()
	} else {
		printText(", not Capybara's, see disk")
	}
	put('\n')
	u.ready = true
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

func (u *unit) mount() {
	u.store.unit = u
	if msg := u.store.mountFiles(&u.sharedDisk, &u.volume); msg != "" {
		printText(msg)
		return
	}
	printText("WFS2 mounted")
	if u.volume.ReadOnly() {
		printText(" read-only")
	}
	if u.volume.Damaged() {
		printText(", files are missing because the disk is damaged")
	}
	u.store.mount()
}

// leave forgets a disk that is gone, once nobody works with it any more. What
// guests had open is closed. It returns false until then.
func (u *unit) leave() bool {
	if u.busy || u.store.busy || u.main {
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
					f.index = 0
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
	forgetUpdates(&u.sharedDisk)
	u.disk.Close()
	clear(bytesOf(uintptr(unsafe.Pointer(u)), unsafe.Sizeof(*u)))
	return true
}

// describe prints the size of the disk, and what it says about itself.
func (u *unit) describe() {
	printNumber(u.Sectors() >> 11)
	printText(" MiB")
	space, some := true, false // several count as one
	for _, ch := range u.disk.Model() {
		if ch != ' ' {
			if !some {
				printText(", ")
			} else if space {
				put(' ')
			}
			put(ch)
			some = true
		}
		space = ch == ' '
	}
}

func listUnitVolumes() {
	for i := range units {
		if u := &units[i]; u.usable() && u.volume.Mounted() {
			var prefix [7]byte
			n := copy(prefix[:], u.name())
			prefix[n] = ':'
			u.store.Lock()
			u.store.list(prefix[:n+1])
			u.store.Unlock()
		}
	}
}
