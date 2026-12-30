// Package block defines the synchronous sector interface shared by the
// VirtIO driver, image tools and filesystem tests.
package block

const (
	SectorSize  = 512
	MaxTransfer = 64 << 10
	MaxBatch    = 256 << 10
)

// A Device transfers whole contiguous sectors up to MaxTransfer.
// A mounted filesystem can opt in to transfers up to MaxBatch when
// supported by the device. Flush orders and commits all preceding
// writes. No caller buffer is retained after a call.
type Device interface {
	Sectors() uint64
	ReadOnly() bool
	Read(sector uint64, dst []byte) bool
	Write(sector uint64, src []byte) bool
	Flush() bool
}

// Of the first sector of an SD card or a drive with boot files, which
// internal/bootimage made. Capybara's disk is the last partition, behind them.
// It goes on to the end of the card, whatever the table says, since an image
// does not know how large the card is.
const (
	CardSignature = 0x50493201
	CardPartition = 0xda // no file system that a PC would know
)

// CardStart returns the first sector of the disk on such a card, or zero.
func CardStart(sector []byte) uint64 {
	word := func(at int) uint32 {
		return uint32(sector[at]) | uint32(sector[at+1])<<8 | uint32(sector[at+2])<<16 | uint32(sector[at+3])<<24
	}
	if word(440) != CardSignature || word(508)>>16 != 0xaa55 || sector[498] != CardPartition {
		return 0
	}
	return uint64(word(502))
}

func Valid(capacity, sector uint64, size int) bool {
	return size <= MaxTransfer && ValidBatch(capacity, sector, size)
}

// ValidBatch checks the entire range before a batch can be split.
func ValidBatch(capacity, sector uint64, size int) bool {
	return size > 0 && size <= MaxBatch && size%SectorSize == 0 &&
		sector < capacity && uint64(size/SectorSize) <= capacity-sector
}
