// Package fs implements Capybara's flat, copy-on-write filesystem. The
// on-disk encoding is independent of Go's struct layout and byte order.
package fs

import "github.com/adrianliechti/capybara/internal/block"

const (
	recordSize    = 64
	pageSize      = 4096
	pageSectors   = pageSize / block.SectorSize
	MaxFiles      = pageSize/recordSize - 1
	MaxName       = 48
	MaxSize       = block.MaxTransfer
	extentSectors = MaxSize / block.SectorSize
	// Keep one spare extent even with a full directory.
	Sectors = 2*pageSectors + (MaxFiles+1)*extentSectors
	magic   = 0x31534657 // "WFS1"
)

// Each directory page has a 64-byte header, then 63 file records.
// Header: CRC32 of bytes [4:], magic, generation (uint64).
// Record: name length (zero if unused), extent index, two reserved
// bytes, byte length, data CRC32, four reserved bytes, name.
type page [pageSize]byte
type record []byte

func u32(p []byte) uint32 {
	return uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16 | uint32(p[3])<<24
}

func put32(p []byte, n uint32) {
	p[0], p[1], p[2], p[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
}

// IEEE CRC-32, without a lookup table or runtime initialization.
func checksum(data []byte) uint32 {
	sum := ^uint32(0)
	for _, b := range data {
		sum ^= uint32(b)
		for i := 0; i < 8; i++ {
			sum = sum>>1 ^ (0xedb88320 & -(sum & 1))
		}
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

func (p *page) seal(generation uint64) {
	put32(p[4:], magic)
	put32(p[8:], uint32(generation))
	put32(p[12:], uint32(generation>>32))
	put32(p[:], checksum(p[4:]))
}

func (p *page) entry(i int) record {
	start := (i + 1) * recordSize
	return p[start : start+recordSize]
}

func (r record) name() []byte   { return r[16 : 16+int(r[0])] }
func (r record) size() int      { return int(u32(r[4:])) }
func (r record) sector() uint64 { return 2*pageSectors + uint64(r[1])*extentSectors }
func (r record) setName(name []byte) {
	r[0] = byte(len(name))
	clear(r[16:])
	copy(r[16:], name)
}

func (p *page) valid() bool {
	if u32(p[4:]) != magic || u32(p[:]) != checksum(p[4:]) {
		return false
	}
	var used uint64
	for i := 0; i < MaxFiles; i++ {
		r := p.entry(i)
		if r[0] == 0 {
			continue
		}
		if r[0] > MaxName || r[1] > MaxFiles || r.size() > MaxSize ||
			!validName(r.name()) || used&(1<<r[1]) != 0 {
			return false
		}
		used |= 1 << r[1]
		for j := 0; j < i; j++ {
			if same(r.name(), p.entry(j).name()) {
				return false
			}
		}
	}
	return true
}

func (p *page) find(name []byte) int {
	for i := 0; i < MaxFiles; i++ {
		if same(name, p.entry(i).name()) {
			return i
		}
	}
	return -1
}

func (p *page) freeExtent() byte {
	var used uint64
	for i := 0; i < MaxFiles; i++ {
		if r := p.entry(i); r[0] != 0 {
			used |= 1 << r[1]
		}
	}
	for n := byte(0); ; n++ {
		if used&(1<<n) == 0 {
			return n
		}
	}
}
