// Package piboot provides the Pi RAM disk and decodes firmware memory mappings.
package piboot

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// RAMDisk implements the same sector interface as VirtIO. The boot partition is
// owned by the firmware and is never presented to the filesystem.
type RAMDisk [fs.Sectors * block.SectorSize]byte

func (*RAMDisk) Sectors() uint64 { return fs.Sectors }
func (*RAMDisk) ReadOnly() bool  { return false }
func (*RAMDisk) Flush() bool     { return true }

func (d *RAMDisk) Read(sector uint64, b []byte) bool {
	if !block.Valid(fs.Sectors, sector, len(b)) {
		return false
	}
	copy(b, d[int(sector)*block.SectorSize:])
	return true
}

func (d *RAMDisk) Write(sector uint64, b []byte) bool {
	if !block.Valid(fs.Sectors, sector, len(b)) {
		return false
	}
	copy(d[int(sector)*block.SectorSize:], b)
	return true
}
