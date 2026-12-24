//go:build baremetal

package main

const (
	updateMachine  = "pc"
	bootCandidates = 1
)

// bootCandidate returns the drive if the loader kernel/amd64/choose.c has read
// this version from it.
func bootCandidate(int) (wholeDisk, *sharedDisk) {
	if drive.place == 0 || drive.place != load32(bootPlace) || drive.Size() == 0 {
		return nil, nil
	}
	return &drive, &drives
}

// tellFirmware has nothing to do. The loader reads what to start.
func tellFirmware() {}
