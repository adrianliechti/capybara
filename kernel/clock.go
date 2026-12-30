//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// vdso is a page that every process can execute. It holds an ELF image
// with a clock_gettime that reads the CPU's counter without a system call.
// Go's scheduler asks for the time constantly, and Roomette once for every
// entry of its guest.
const vdso = vm.Limit - 16<<20

// clock converts the CPU's counter. The vDSO's code uses the same numbers
// and the same arithmetic, so its times compare with the kernel's.
type clock struct {
	scale uint64 // nanoseconds per tick, times 1<<32
	wall  uint64 // nanoseconds from 1970 to when the counter was zero
}

var system clock

// setWall corrects the wall clock, also for the processes that run. The
// change is a single word, so nobody sees half of it. Monotonic time does not
// depend on it.
func (c *clock) setWall(wall uint64) {
	c.wall = wall
	for _, p := range processes {
		if p != nil && p.root != 0 {
			if page := p.privatePhysical(vdso, vm.Read); page != 0 {
				(*clock)(unsafe.Pointer(page + vdsoData)).wall = wall
			}
		}
	}
}

// nanoseconds is ticks*scale>>32 without losing the upper half of the product.
func (c *clock) nanoseconds(ticks uint64) uint64 {
	high, low := ticks>>32, ticks&(1<<32-1)
	return high*c.scale + low*(c.scale>>32) + low*(c.scale&(1<<32-1))>>32
}

const (
	vdsoData    = 0x200 // clock, also in vdso_*.s
	vdsoCode    = 0x240
	vdsoSize    = 0x100
	vdsoStrings = "\x00" + vdsoName + "\x00" + vdsoVersion + "\x00linux-vdso.so.1\x00"
)

// vdsoImage is the part of an ELF shared object that finds one function.
type vdsoImage struct {
	header struct {
		ident          [16]byte
		kind, machine  uint16
		version        uint32
		entry, ph, sh  uint64
		flags          uint32
		size, phSize   uint16
		phCount        uint16
		shSize, shNum  uint16
		shStringsIndex uint16
	}
	segments [2]struct {
		kind, flags                                         uint32
		offset, address, physical, fileSize, memSize, align uint64
	}
	dynamic [10]struct{ tag, value uint64 }
	symbols [2]struct {
		name        uint32
		info, other byte
		section     uint16
		value, size uint64
	}
	// One bucket with the one symbol.
	buckets, chains, bucket uint32
	chain                   [2]uint32
	versym                  [2]uint16
	version                 struct {
		version, flags, index, count uint16
		hash, aux, next              uint32
		name, nextName               uint32
	}
	strings [len(vdsoStrings)]byte
}

// The image, the clock and the code must not overlap.
var _ [vdsoData - unsafe.Sizeof(vdsoImage{})]byte
var _ [vdsoCode - vdsoData - unsafe.Sizeof(clock{})]byte

func vdsoFunction() uintptr

// mapVDSO fills a fresh address space through the direct map.
func (p *memory) mapVDSO() bool {
	if !p.space.Set(vdso, vm.Page, vm.Read|vm.Exec, false) {
		return false
	}
	page := p.physical(vdso, vm.Read)
	if page == 0 {
		return false
	}
	v := (*vdsoImage)(unsafe.Pointer(page))
	h := &v.header
	copy(h.ident[:], "\x7fELF\x02\x01\x01")
	h.kind, h.machine, h.version = 3, elfMachine, 1
	h.ph = uint64(unsafe.Offsetof(v.segments))
	h.size, h.phSize, h.phCount = uint16(unsafe.Sizeof(v.header)), uint16(unsafe.Sizeof(v.segments[0])), 2
	load, dynamic := &v.segments[0], &v.segments[1]
	load.kind, load.flags, load.fileSize, load.memSize, load.align = 1, 5, vm.Page, vm.Page, vm.Page
	at := uint64(unsafe.Offsetof(v.dynamic))
	size := uint64(unsafe.Sizeof(v.dynamic))
	dynamic.kind, dynamic.flags, dynamic.offset, dynamic.address = 2, 4, at, at
	dynamic.fileSize, dynamic.memSize, dynamic.align = size, size, 8
	d := &v.dynamic
	d[0].tag, d[0].value = 5, uint64(unsafe.Offsetof(v.strings))          // DT_STRTAB
	d[1].tag, d[1].value = 6, uint64(unsafe.Offsetof(v.symbols))          // DT_SYMTAB
	d[2].tag, d[2].value = 4, uint64(unsafe.Offsetof(v.buckets))          // DT_HASH
	d[3].tag, d[3].value = 0x6ffffffc, uint64(unsafe.Offsetof(v.version)) // DT_VERDEF
	d[4].tag, d[4].value = 0x6ffffffd, 1                                  // DT_VERDEFNUM
	d[5].tag, d[5].value = 0x6ffffff0, uint64(unsafe.Offsetof(v.versym))  // DT_VERSYM
	d[6].tag, d[6].value = 10, uint64(len(vdsoStrings))                   // DT_STRSZ
	d[7].tag, d[7].value = 11, uint64(unsafe.Sizeof(v.symbols[0]))        // DT_SYMENT
	d[8].tag, d[8].value = 14, uint64(3+len(vdsoName)+len(vdsoVersion))   // DT_SONAME
	symbol := &v.symbols[1]
	symbol.name, symbol.info, symbol.section = 1, 0x12, 1 // global function
	symbol.value, symbol.size = vdsoCode, vdsoSize
	v.buckets, v.chains, v.bucket = 1, 2, 1
	// The dynamic linker also loads the vDSO. Its version definition and
	// the corresponding index on the clock symbol must agree.
	v.version.version, v.version.index, v.version.count = 1, 2, 1
	v.versym[1] = v.version.index
	v.version.hash, v.version.name = vdsoHash, uint32(2+len(vdsoName))
	v.version.aux = uint32(unsafe.Offsetof(v.version.name))
	copy(v.strings[:], vdsoStrings)
	*(*clock)(unsafe.Pointer(page + vdsoData)) = system
	copy(raw(uint64(page+vdsoCode), vdsoSize), raw(uint64(vdsoFunction()), vdsoSize))
	installRestorer(page)
	cleanCode(page)
	syncGuestCode()
	return true
}
