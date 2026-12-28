//go:build baremetal

// Bochs has no microvm VirtIO devices. For this test build alone, use a
// WFS2 disk loaded into the boot payload area and the PC's RDRAND path.
// The shell, process launcher, permissions and /dev/kvm are unchanged.
package main

import "github.com/adrianliechti/capybara/internal/block"

type ramDisk struct{ base uint64 }

var bochsDisk = ramDisk{base: elfBase}

func initStorage() (block.Device, string) { return &bochsDisk, "" }
func diskName() string                    { return "RAM disk" }

//go:noinline
func fixedDrive(i int) (string, block.Device) {
	if i == 0 {
		return "ram", &bochsDisk
	}
	return "", nil
}
func initLink() string          { return "no network device" }
func startRandom()              {}
func randomBytes(b []byte) bool { return hardwareRandomBytes(b) }

func (d *ramDisk) Sectors() uint64 {
	return min(uint64(load32(bootGuestSize)), elfLimit-elfBase) / block.SectorSize
}
func (d *ramDisk) Flush() bool    { return true }
func (d *ramDisk) ReadOnly() bool { return false }
func (d *ramDisk) Read(sector uint64, dst []byte) bool {
	if !block.Valid(d.Sectors(), sector, len(dst)) {
		return false
	}
	copy(dst, physicalMemory(d.base+sector*block.SectorSize, uint64(len(dst))))
	return true
}
func (d *ramDisk) Write(sector uint64, src []byte) bool {
	if !block.Valid(d.Sectors(), sector, len(src)) {
		return false
	}
	copy(physicalMemory(d.base+sector*block.SectorSize, uint64(len(src))), src)
	return true
}
