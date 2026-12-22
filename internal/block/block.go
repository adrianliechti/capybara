// Package block defines the synchronous sector interface shared by the
// VirtIO driver, image tools and filesystem tests.
package block

const (
	SectorSize  = 512
	MaxTransfer = 64 << 10
)

// A Device transfers whole contiguous sectors. Flush orders and commits
// all preceding writes. No caller buffer is retained after a call.
type Device interface {
	Sectors() uint64
	ReadOnly() bool
	Read(sector uint64, dst []byte) bool
	Write(sector uint64, src []byte) bool
	Flush() bool
}

func Valid(capacity, sector uint64, size int) bool {
	return size > 0 && size <= MaxTransfer && size%SectorSize == 0 &&
		sector < capacity && uint64(size/SectorSize) <= capacity-sector
}
