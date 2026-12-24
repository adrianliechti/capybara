//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

const (
	updateMachine  = "pi"
	bootCandidates = 2 + maxUnits
)

// bootCandidate returns a disk that a Raspberry Pi can start from, and who
// else uses it. There is none without a device.
func bootCandidate(i int) (wholeDisk, *sharedDisk) {
	if !onPi() {
		return nil, nil
	}
	share := func(d block.Device) *sharedDisk {
		if drives.Device == d {
			return &drives
		}
		return &updates.alone
	}
	switch i {
	case 0:
		fixedDrive(0) // which it may have to start
		if card.size != 0 {
			return &card, share(&card)
		}
	case 1:
		if drive.Size() != 0 {
			return &drive, share(&drive)
		}
	default:
		if i-2 >= len(units) {
			break
		}
		u := &units[i-2]
		if u.Device == nil || !u.ready || u.disk.Gone() || u.reserved {
			break
		}
		if u.main {
			return &u.disk, &drives
		}
		return &u.disk, &u.sharedDisk
	}
	return nil, nil
}

func (d *sdCard) Size() uint64 { return d.size }

func (d *sdCard) Whole(sector uint64, data []byte, write bool) bool {
	return block.Valid(d.size, sector, len(data)) && !(write && d.readOnly) && d.transfer(sector, data, write)
}

// tellFirmware has the firmware start the other partition next time, whatever
// autoboot.txt says, and only once. It forgets that when the power is lost.
func tellFirmware() {
	flags := [1]uint32{1} // tryboot
	property(0x38064, flags[:])
	property(0x30048, nil) // a reset comes
}
