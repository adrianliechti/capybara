//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

// The devices of a machine that has them on PCI, see uefi.go.

func initPCIStorage() (block.Device, string) {
	initUnits()
	problem := "no NVMe, SATA or SCSI disk"
	if pci := pciFind(nvmeClass); pci != 0 {
		if problem = drive.init(pci.open(16<<10), 0); problem == "" {
			drive.place = uint32(uintptr(pci)-acpi.ecam)>>12 + 1
			problem = drive.find()
		}
	}
	startSATA()
	startSCSI()
	if problem == "" {
		return &drive, ""
	}
	if findFixedDisk() || findUSBDisk() {
		return units[mainUnit].Device, ""
	}
	if ahci.found() || scsi.count != 0 {
		problem = "no disk is Capybara's, see disk"
	}
	return &drive, problem
}

// needsPCIDisk tells whether a USB or SATA disk of Capybara would be the main
// one.
func needsPCIDisk() bool { return !volume.Mounted() }

// newPCIDisk says whether this is the first start from a disk with an image
// for a PC, which cannot know its size.
func newPCIDisk() bool {
	first := drive.First()
	if mainUnit >= 0 {
		first = units[mainUnit].first
	}
	return first != 0 && store.Blank(disk)
}

// Only used when the network controller has no usable interrupt.
var nicLastRX uint64

// pollPCI serves what has no interrupt.
func pollPCI(now uint64, deadline *uint64) {
	if usbReady {
		pollUSB(now)
		*deadline = min(*deadline, now+frequency()/125)
	}
	pollFixedDisks(now)
	if devices.PS2.Found {
		pollPS2()
		*deadline = min(*deadline, now+frequency()/125)
	}
	if nicPolled && link != nil {
		// A millisecond per batch of ACKs stalls a single TCP stream.
		// Poll at 50 us during a burst, then return to the idle rate.
		second := frequency()
		pause := second / 1000
		if now-nicLastRX < second/500 {
			pause = second / 20000
		}
		*deadline = min(*deadline, now+pause)
	}
}

// The disks inside of a PC are those behind SATA and SCSI controllers.
func hasFixedDisks() bool { return ahci.count != 0 || scsi.count != 0 }

func findFixedDisk() bool {
	return hasFixedDisks() && findMain(sataDisks.first, len(units), 300, takeSATA)
}

var fixedNext uint64

// pollFixedDisks runs on CPU 0. Others can have the kernel while it waits.
func pollFixedDisks(now uint64) {
	if !hasFixedDisks() || now < fixedNext {
		return
	}
	letGo()
	takeSATA()
	takeBack()
	for i := sataDisks.first; i < len(units); i++ {
		// A disk that is busy is there, or its request finds out.
		if u := &units[i]; u.Device != nil && !u.share().busy {
			u.share().begin()
			u.disk.Start()
			u.share().end()
		}
	}
	fixedNext = counter() + frequency()/2
	if pollUnits() {
		redraw()
	}
}
