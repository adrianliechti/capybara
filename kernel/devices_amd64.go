//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

func initStorage() (block.Device, string) {
	if !onPC() {
		return &virtioBlock, virtioBlock.init()
	}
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
	if findSATADisk() || findUSBDisk() {
		return units[mainUnit].Device, ""
	}
	if ahci.found() || scsi.count != 0 {
		problem = "no disk is Capybara's, see disk"
	}
	return &drive, problem
}

func initLink() string {
	if !onPC() {
		return nic.init()
	}
	startUSB()
	startPS2()
	if devices.Errors == 0 {
		bootDetail(printUSB)
	} else {
		printUSB()
	}
	return startNIC()
}

// startRandom prepares randomBytes.
func startRandom() {
	if !onPC() {
		rng.init(4, 0)
	}
	hdmi.memory, hdmi.mhz = (frames.Total()+1<<30-1)>>30, frequency()/1000000
}

func randomBytes(b []byte) bool {
	if !onPC() {
		return rng.read(b)
	}
	return hardwareRandomBytes(b)
}

// fixedDrive returns the name of a drive that is part of the machine. It has no
// sectors if it is not there.
func fixedDrive(i int) (string, block.Device) {
	switch {
	case i != 0:
		return "", nil
	case onPC():
		return "nvme", &drive
	}
	return "virtio", &virtioBlock
}

func diskName() string {
	if usesNVMe() {
		return "NVMe"
	}
	if usesSATA() {
		return "SATA disk"
	}
	if usesSCSI() {
		return "SCSI disk"
	}
	if usesUSB() {
		return "USB disk"
	}
	return "VirtIO block"
}
