// Package update replaces Capybara itself. The disk that a machine starts from
// has two slots, each with room for a complete version, and one sector that
// says which of them starts. The slot of the version that runs is never
// written. A new version starts once, and only one that then works stays.
package update

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// The disk in sectors, the same on the card of a Raspberry Pi and the drive of
// a PC. It has four partitions:
//
//  1. FAT32 with the file autoboot.txt, whose only sector is the one that
//     decides, and on a PC also with the loader that reads it
//  2. slot A
//  3. slot B
//  4. Capybara's files and volumes, see block.CardStart
//
// The firmware of a Pi starts from a partition, so a slot there is a FAT32 file
// system. The one of a PC has a program for UEFI from headSectors on.
const (
	MiB = 1 << 20 / block.SectorSize

	BootStart   = 1 * MiB
	SlotStart   = 37 * MiB
	SlotSectors = 110 * MiB
	DataStart   = SlotStart + 2*SlotSectors

	// In the first partition, as internal/bootimage lays it out.
	RootSector  = BootStart + 32 + 2*576
	StateSector = RootSector + 1

	// From the start of a slot. No FAT32 uses the sector of the header.
	HeaderSector = 8
	HeadSectors  = 16
)

// Slots have the numbers 1 and 2, and the names A and B.
const (
	A = 1
	B = 2
)

func other(slot int) int { return A + B - slot }

func start(slot int) uint64 { return SlotStart + uint64(slot-A)*SlotSectors }

const (
	magic      = 0x31544f4c53504143 // CAPSLOT1
	MaxVersion = 48
	stampSize  = 8
)

// Header describes what is in a slot. An update file is the start of a slot,
// up to its last sector in use, so it has the header at the same place.
type Header struct {
	Sum uint32 // CRC-32 of all sectors, see add
	// Stamp is where a slot has its own number and the checksum, for a kernel
	// whose loader does not tell from where it comes, or zero.
	Stamp   uint32
	Size    uint64 // in bytes, whole sectors
	machine [8]byte
	version [MaxVersion]byte
}

// Machine is the kind of machine that the version is for.
func (h *Header) Machine() []byte { return trim(h.machine[:]) }
func (h *Header) Version() []byte { return trim(h.version[:]) }

func trim(b []byte) []byte {
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	return b[:n]
}

// Read returns false for a sector without a header that makes sense.
func (h *Header) Read(sector []byte) bool {
	*h = Header{}
	if get64(sector) != magic || get32(sector[508:]) != fs.Checksum(0, sector[:508]) {
		return false
	}
	h.Sum, h.Stamp, h.Size = get32(sector[8:]), get32(sector[12:]), get64(sector[16:])
	copy(h.machine[:], sector[24:])
	copy(h.version[:], sector[32:])
	return h.Size > HeadSectors*block.SectorSize && h.Size <= SlotSectors*block.SectorSize && h.Size%block.SectorSize == 0 &&
		(h.Stamp == 0 || h.Stamp >= HeadSectors*block.SectorSize && uint64(h.Stamp)+stampSize <= h.Size)
}

func (h *Header) write(sector []byte) {
	clear(sector)
	put64(sector, magic)
	put32(sector[8:], h.Sum)
	put32(sector[12:], h.Stamp)
	put64(sector[16:], h.Size)
	copy(sector[24:], h.machine[:])
	copy(sector[32:], h.version[:])
	put32(sector[508:], fs.Checksum(0, sector[:508]))
}

// add continues the checksum with the part of a slot from a byte on. The header
// and the stamp count as zeros, which this also leaves in the part.
func (h *Header) add(sum uint32, at uint64, part []byte) uint32 {
	blank(part, at, HeaderSector*block.SectorSize, block.SectorSize)
	if h.Stamp != 0 {
		blank(part, at, uint64(h.Stamp), stampSize)
	}
	return fs.Checksum(sum, part)
}

func blank(part []byte, at, first, size uint64) {
	for i := max(at, first); i < min(at+uint64(len(part)), first+size); i++ {
		part[i-at] = 0
	}
}

// stamp writes the slot's number and the checksum, as far as they are in this
// part.
func (h *Header) stamp(part []byte, at uint64, slot int) {
	if h.Stamp == 0 {
		return
	}
	var value [stampSize]byte
	put32(value[:], uint32(slot))
	put32(value[4:], h.Sum)
	for i, b := range value {
		if p := uint64(h.Stamp) + uint64(i); p >= at && p-at < uint64(len(part)) {
			part[p-at] = b
		}
	}
}

// Seal writes the header of an image that starts a slot, and the stamp for that
// slot. The tools that build images use it.
func Seal(image []byte, machine, version string, stamp uint32, slot int) bool {
	h := Header{Stamp: stamp, Size: uint64(len(image))}
	copy(h.machine[:], machine)
	copy(h.version[:], version)
	h.Sum = h.add(0, 0, image)
	h.stamp(image, 0, slot)
	sector := image[HeaderSector*block.SectorSize:][:block.SectorSize]
	h.write(sector)
	return len(machine) <= len(h.machine) && len(version) <= len(h.version) && new(Header).Read(sector)
}

// Check reads the header of a whole image and compares the checksum. The image
// is of no use afterwards.
func (h *Header) Check(image []byte) bool {
	return len(image) > HeadSectors*block.SectorSize && h.Read(image[HeaderSector*block.SectorSize:][:block.SectorSize]) &&
		h.Size == uint64(len(image)) && h.add(0, 0, image) == h.Sum
}

func get32(p []byte) uint32 {
	return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16 | uint32(p[3])<<24
}
func get64(p []byte) uint64 { return uint64(get32(p)) | uint64(get32(p[4:]))<<32 }
func put32(p []byte, n uint32) {
	p[0], p[1], p[2], p[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
}
func put64(p []byte, n uint64) { put32(p, uint32(n)); put32(p[4:], uint32(n>>32)) }
