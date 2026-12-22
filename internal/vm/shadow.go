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

// Walk returns a page-aligned RAM offset and the permissions Capybara
// may cache in a shadow PTE. Linux handles missing pages, access and
// dirty bits, and copy-on-write. Roomette interprets valid accesses
// that the hardware cannot represent, such as execute-only mappings.
func (g GuestAddressSpace) Walk(mem GuestRAM, va, access uint64) (uint64, uint64, bool) {
	if va>>48 != 0 || (g.PhysicalBase|g.PageTableRoot)%Page != 0 ||
		g.PhysicalBase >= g.RAMSize || g.RAMSize-g.PhysicalBase < Page {
		return 0, 0, false
	}
	lastPage := g.RAMSize - g.PhysicalBase - Page
	next := g.PageTableRoot
	for shift := 39; shift >= 12; shift -= 9 {
		if next > lastPage {
			return 0, 0, false
		}
		pteOffset := g.PhysicalBase + next + ((va>>shift)&511)*8
		pte, ok := mem.ReadPTE(pteOffset)
		if !ok || pte&validPTE == 0 {
			return 0, 0, false
		}
		next = (pte >> 10 & ((1 << 44) - 1)) << 12
		if shift != 12 {
			if pte&(readPTE|writePTE|execPTE) != 0 {
				return 0, 0, false // no large pages in this ABI
			}
			continue
		}
		const required = readPTE | userPTE | accessedPTE
		if next > lastPage || pte&required != required {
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
	return 0, 0, false
}
