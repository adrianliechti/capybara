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
	return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16 | uint32(p[3])<<24
}

func put32(p []byte, n uint32) {
	p[0], p[1], p[2], p[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
}

var crcTable [256]uint32

// checksum is the IEEE CRC-32.
func checksum(data []byte) uint32 { return update(0, data) }

// Checksum continues one for others. It starts with zero.
func Checksum(sum uint32, data []byte) uint32 { return update(sum, data) }

// update continues a checksum. The kernel has no initialization of packages,
// so the first use fills the table.
func update(sum uint32, data []byte) uint32 {
	if crcTable[1] == 0 {
		for i := range crcTable {
			c := uint32(i)
			for range 8 {
				c = c>>1 ^ (0xedb88320 & -(c & 1))
			}
			crcTable[i] = c
		}
	}
	sum = ^sum
	for _, b := range data {
		sum = crcTable[byte(sum)^b] ^ sum>>8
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
