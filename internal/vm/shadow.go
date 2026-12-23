package vm

// GuestAddressSpace describes Linux's four-level page tables in Roomette.
// PhysicalBase is the offset of physical address zero in the VMM's RAM.
// PageTableRoot is a byte address relative to PhysicalBase.
type GuestAddressSpace struct {
	RAMSize, PhysicalBase, PageTableRoot uint64
}

// GuestRAM reads a little-endian word at a checked offset in the VMM's
// linear memory. It must also check that the VMM still owns the backing.
type GuestRAM interface {
	ReadPTE(offset uint64) (uint64, bool)
}

const (
	validPTE    = 1 << 0
	readPTE     = 1 << 1
	writePTE    = 1 << 2
	execPTE     = 1 << 3
	userPTE     = 1 << 4
	accessedPTE = 1 << 6
	dirtyPTE    = 1 << 7
)

// Table returns the page-aligned RAM offset of the last-level table with
// the entry for va. The next 511 entries describe the pages next to it.
func (g GuestAddressSpace) Table(mem GuestRAM, va uint64) (uint64, bool) {
	if va>>48 != 0 || (g.PhysicalBase|g.PageTableRoot)%Page != 0 ||
		g.PhysicalBase >= g.RAMSize || g.RAMSize-g.PhysicalBase < Page {
		return 0, false
	}
	lastPage := g.RAMSize - g.PhysicalBase - Page
	if g.PageTableRoot > lastPage {
		return 0, false
	}
	table := g.PhysicalBase + g.PageTableRoot
	for shift := 39; shift > 12; shift -= 9 {
		pte, ok := mem.ReadPTE(table + (va>>shift&511)*8)
		// There are no large pages in this ABI.
		if !ok || pte&(validPTE|readPTE|writePTE|execPTE) != validPTE {
			return 0, false
		}
		next := frame(pte)
		if next > lastPage {
			return 0, false
		}
		table = g.PhysicalBase + next
	}
	return table, true
}

func frame(pte uint64) uint64 { return pte >> 10 & (1<<44 - 1) << 12 }

// Page decodes one entry of a last-level table. It returns a page-aligned
// RAM offset and the permissions Capybara may cache in a shadow PTE. Linux
// handles missing pages, access and dirty bits, and copy-on-write. Roomette
// interprets valid accesses that the hardware cannot represent, such as
// execute-only mappings.
func (g GuestAddressSpace) Page(pte, access uint64) (uint64, uint64, bool) {
	const required = validPTE | readPTE | userPTE | accessedPTE
	next := frame(pte)
	if pte&required != required || g.PhysicalBase >= g.RAMSize ||
		g.RAMSize-g.PhysicalBase < Page || next > g.RAMSize-g.PhysicalBase-Page {
		return 0, 0, false
	}
	permissions := uint64(Read)
	if pte&(writePTE|dirtyPTE) == writePTE|dirtyPTE {
		permissions |= Write
	}
	if pte&execPTE != 0 {
		permissions |= Exec
	}
	if access == 0 || access&^permissions != 0 {
		return 0, 0, false
	}
	return g.PhysicalBase + next, permissions, true
}
