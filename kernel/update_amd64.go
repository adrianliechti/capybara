//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/sata"

const (
	updateMachine  = "pc"
	bootCandidates = 1 + maxUnits
)

// bootCandidate returns a disk that the loader kernel/amd64/choose.c can have
// read this version from. It tells where PCI has the controller. That is enough
// to know an NVMe drive, but others share theirs.
func bootCandidate(i int) (wholeDisk, *sharedDisk) {
	nvme := drive.place != 0 && drive.place == load32(bootPlace)
	switch {
	case i == 0 && nvme && drive.Size() != 0:
		return &drive, shareOf(&drive)
	case i != 0 && !nvme:
		return bootUnit(i - 1)
	}
	return nil, nil
}

func (u *unit) whole() wholeDisk {
	switch disk := u.Device.(type) {
	case *sata.Disk:
		return disk
	case *scsiDisk:
		return disk
	}
	return &u.stick
}

// tellFirmware has nothing to do. The loader reads what to start.
func tellFirmware() {}
