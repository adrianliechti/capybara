// Package fs implements Capybara's copy-on-write filesystem and its volume
// store. The on-disk encoding is independent of Go's struct layout and byte
// order.
package fs

import "github.com/adrianliechti/capybara/internal/block"

// The table of the volume store is one page. It has a header of 64 bytes, then
// records of the same size. See Store.
const (
	recordSize  = 64
	pageSize    = 4096
	pageSectors = pageSize / block.SectorSize
	pageRecords = pageSize/recordSize - 1
)

type page [pageSize]byte
type record []byte

func u32(p []byte) uint32 {
	_ = p[3]
	return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16 | uint32(p[3])<<24
}

func put32(p []byte, n uint32) {
	_ = p[3]
	p[0], p[1], p[2], p[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
}

// These are the two halves of the IEEE byte lookup. Indexing by
// nibble keeps the shared tables small and immutable, including when
// two host threads first open unrelated volumes.
var crcLow = [16]uint32{
	0x00000000, 0x77073096, 0xee0e612c, 0x990951ba,
	0x076dc419, 0x706af48f, 0xe963a535, 0x9e6495a3,
	0x0edb8832, 0x79dcb8a4, 0xe0d5e91e, 0x97d2d988,
	0x09b64c2b, 0x7eb17cbd, 0xe7b82d07, 0x90bf1d91,
}

var crcHigh = [16]uint32{
	0x00000000, 0x1db71064, 0x3b6e20c8, 0x26d930ac,
	0x76dc4190, 0x6b6b51f4, 0x4db26158, 0x5005713c,
	0xedb88320, 0xf00f9344, 0xd6d6a3e8, 0xcb61b38c,
	0x9b64c2b0, 0x86d3d2d4, 0xa00ae278, 0xbdbdf21c,
}

func crcByte(b byte) uint32 { return crcLow[b&15] ^ crcHigh[b>>4] }

// checksum is the IEEE CRC-32.
func checksum(data []byte) uint32 { return update(0, data) }

// Checksum continues one for others. It starts with zero.
func Checksum(sum uint32, data []byte) uint32 { return update(sum, data) }

func update(sum uint32, data []byte) uint32 {
	sum = ^sum
	for _, b := range data {
		sum = crcByte(byte(sum)^b) ^ sum>>8
	}
	return ^sum
}

func validName(name []byte) bool {
	if len(name) == 0 || len(name) > MaxName ||
		(len(name) == 1 && name[0] == '.') ||
		(len(name) == 2 && name[0] == '.' && name[1] == '.') {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func same(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *page) generation() uint64 {
	return uint64(u32(p[8:])) | uint64(u32(p[12:]))<<32
}

func (p *page) entry(i int) record {
	start := (i + 1) * recordSize
	return p[start : start+recordSize]
}
