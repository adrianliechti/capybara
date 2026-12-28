//go:build baremetal

package main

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
	switch i {
	case 0:
		fixedDrive(0) // which it may have to start
		if card.Size() != 0 {
			return &card, shareOf(&card)
		}
	case 1:
		if drive.Size() != 0 {
			return &drive, shareOf(&drive)
		}
	default:
		return bootUnit(i - 2)
	}
	return nil, nil
}

// tellFirmware has the firmware start the other partition next time, whatever
// autoboot.txt says, and only once. It forgets that when the power is lost.
func tellFirmware() {
	flags := [1]uint32{1} // tryboot
	property(0x38064, flags[:])
	property(0x30048, nil) // a reset comes
}
