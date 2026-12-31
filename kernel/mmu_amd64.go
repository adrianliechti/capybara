//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

const (
	present    = 1
	writePage  = 2
	userAccess = 4
	uncached   = 1 << 4
	largePage  = 1 << 7
	allSpaces  = 1 << 8  // stays cached when CR3 changes, see initSpaces
	aliased    = 1 << 9  // ignored by the CPU
	sharedPage = 1 << 10 // owned by sharedMemory
	filePage   = 1 << 11 // read-only page of a file snapshot
	noExec     = 1 << 63
	tableDesc  = present | writePage | userAccess
)

const directMap = 0xffff800000000000
const kernelOffset = 0

// Replace the reset ROM's temporary identity map. A user process has its own
// PML4 and PDPT, with shared supervisor-only kernel RAM and direct map.
func initMemory() {
	text, rodata, data, end := sections()
	if end > rootTable {
		power(systemOff) // the kernel overlaps its translation tables
	}
	for addr := uintptr(rootTable); addr < kernelEnd; addr += pageSize {
		*bootTable(addr) = table{}
	}
	bootTable(rootTable)[0] = kernelL1 | tableDesc
	bootTable(rootTable)[256] = directL1 | present | writePage
	bootTable(kernelL1)[1] = kernelRAM | present | writePage
	bootTable(kernelRAM)[0] = kernelImage | present | writePage
	bootTable(kernelRAM)[1] = kernelTail | present | writePage
	for addr := text; addr < ram+4<<20; addr += pageSize {
		flags := uint64(present | allSpaces)
		if addr >= data&^pageMask {
			flags |= writePage
		}
		if addr >= rodata {
			flags |= noExec
		}
		table := uintptr(kernelImage)
		if addr >= ram+2<<20 {
			table = kernelTail
		}
		bootTable(table)[addr/pageSize&511] = uint64(addr) | flags
	}
	for i := 3; i < 512; i++ { // entry 2 is the stack guard
		bootTable(kernelRAM)[i] = uint64(ram+i<<21) | largePage | allSpaces | present | writePage | noExec
	}
	programEnd := uint64(elfLimit)
	if onPC() {
		mapPC()
	} else {
		mapMicroVM()
		programEnd = ramSize()
	}
	switchRoot(rootTable)
	unpackPrograms(programEnd)
	addMemory()
}

func mapMicroVM() {
	// QEMU microvm's GED, VirtIO MMIO and interrupt controllers.
	for addr := uintptr(0xfea00000); addr < 0xff000000; addr += 2 << 20 {
		bootTable(kernelIO)[addr>>21&511] = uint64(addr) | largePage | allSpaces | uncached | present | writePage | noExec
	}
	// QEMU places what does not fit below 3 GiB from 4 GiB on.
	low, high := microVMRAM()
	for addr := uint64(0); addr < high; addr += 1 << 30 {
		if addr < low || addr >= 4<<30 {
			bootTable(directL1)[addr>>30] = addr | largePage | allSpaces | present | writePage | noExec
		}
	}
	bootTable(directL1)[1] = kernelRAM | present | writePage
	bootTable(directL1)[3] = kernelIO | present | writePage
}

func microVMRAM() (low, high uint64) {
	low = min(ramSize(), 3<<30)
	return low, 4<<30 + ramSize() - low
}

func addMemory() {
	if !onPC() {
		low, high := microVMRAM()
		frames.addRAM(2<<20, low)
		frames.addRAM(4<<30, high)
		return
	}
	addRegions()
}

func initRoot(root, l1 uintptr) {
	pageTable(root)[0] = uint64(l1) | tableDesc
	pageTable(root)[256] = pageTable(rootTable)[256]
	pageTable(l1)[1] = pageTable(kernelL1)[1]
}

func isTable(entry uint64) bool    { return entry&(present|largePage) == present }
func isBlock(entry uint64) bool    { return entry&(present|largePage) == present|largePage }
func toBlock(page uint64) uint64   { return page | largePage }
func toPage(block uint64) uint64   { return block &^ largePage }
func forkPage(entry uint64) uint64 { return entry&^writePage | copyOnWrite }
func writable(entry uint64) bool   { return entry&writePage != 0 }

// withoutCache is for pages that a device shares, which sees the caches of a PC.
func withoutCache(page uint64) uint64 { return page }

func permits(entry, access uint64) bool {
	return (access != vm.Write || writable(entry)) && (access != vm.Exec || entry&noExec == 0)
}

func permissions(prot uint64) uint64 {
	flags := uint64(present)
	if prot != 0 {
		flags |= userAccess
	}
	if prot&vm.Write != 0 {
		flags |= writePage
	}
	if prot&vm.Exec == 0 {
		flags |= noExec
	}
	return flags
}

// Every address space has an identifier (PCID), numbered as on ARM64, so that
// its translations survive while others run. The kernel's own root uses 0. A
// CPU without them drops all translations at each switch.
//
// Nothing invalidates another CPU's translations from here. Each CPU knows
// which address spaces it may still have valid translations of, and drops the
// rest of one when it next switches to it. That is the default, so a new CPU
// needs no preparation. A page that the running application only gained needs
// no invalidation at all.
func processASID(slot int) uintptr { return uintptr(1 + slot) }

const addressSpaces = 256

var _ [addressSpaces - 1 - maxProcesses - shadowBanks*shadowSpaces]byte

type addressSpace struct {
	loaded uintptr // identifier of the one in CR3
	valid  [addressSpaces / 64]uint64
}

var usePCID, useINVPCID bool

// useFSBASE says that the CPU has instructions for the bases of FS and GS,
// which take much less time than the MSRs. Programs can use them too.
var useFSBASE bool

func enableCR4(bits uint64)
func invalidateOther(asid uintptr, va uint64)

// The kernel's own mappings are the same in all address spaces and never go
// away, so the CPU may keep them at every switch. No user page is marked so.
func initSpaces() {
	const pge, fsgsbase, pcide = 1 << 7, 1 << 16, 1 << 17
	enableCR4(pge)
	var extended uint32
	if top, _, _, _ := x86CPUID(0, 0); top >= 7 {
		_, extended, _, _ = x86CPUID(7, 0)
	}
	if extended&1 != 0 {
		enableCR4(fsgsbase)
		useFSBASE = true
	}
	_, _, features, _ := x86CPUID(1, 0)
	if features>>17&1 == 0 {
		return
	}
	usePCID, useINVPCID = true, extended>>10&1 != 0
	enableCR4(pcide) // CR3 has the kernel's root, with identifier 0
}

func switchAddressSpace(root uintptr) {
	c, asid := thisCPU(), root&(addressSpaces-1)
	c.loaded = asid
	if !usePCID {
		switchRoot(root &^ pageMask)
		return
	}
	const keep = 1 << 63 // the translations with this identifier
	word, bit := &c.valid[asid/64], uint64(1)<<(asid%64)
	if *word&bit != 0 {
		root |= keep
	}
	*word |= bit
	switchRoot(root)
}

func (c *processor) forget(asid uintptr) {
	c.valid[asid/64%(addressSpaces/64)] &^= 1 << (asid % 64)
}

func invalidateSpace(asid uintptr) {
	if c := thisCPU(); c.loaded == asid {
		invalidate()
	} else {
		c.forget(asid)
	}
	invalidateOthers(asid)
}

func invalidatePage(asid uintptr, va uint64) {
	if c := thisCPU(); c.loaded == asid {
		invalidateLocal(va)
	} else if useINVPCID {
		invalidateOther(asid, va)
	} else {
		c.forget(asid)
	}
	invalidateOthers(asid)
}
func invalidateLocal(va uint64)

// invalidateOthers returns when no other CPU can use old translations of an
// address space. A CPU in the kernel drops them once it gets the lock, see
// lock. One in user mode has to enter the kernel first.
func invalidateOthers(asid uintptr) {
	self := thisCPU()
	for _, c := range cpus[:cpuCount] {
		if c == self {
			continue
		}
		c.forget(asid)
		if c.loaded != asid {
			continue
		}
		c.flush = true
		c.stopUser()
	}
}
