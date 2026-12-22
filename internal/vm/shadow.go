package vm

// Linux in Roomette uses the arch/wasm page-table format. A page number
// is relative to PhysBase in the VMM's linear memory. It is never a
// physical address that can be installed in a CPU descriptor as-is.
type GuestSpace struct {
	Size, PhysBase, PGD uint64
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

// Walk returns a page-aligned offset in guest RAM and the permissions
// which may be cached in a shadow PTE. On failure Roomette checks
// the instruction or reports Linux faults for absent, not-yet-
// accessed, clean and copy-on-write pages. Never widen access to a page
// just because one of its aliases was already mapped.
func (g GuestSpace) Walk(mem GuestRAM, va, access uint64) (uint64, uint64, bool) {
	if va>>48 != 0 || g.PhysBase%Page != 0 || g.PGD%Page != 0 || g.PhysBase >= g.Size || g.Size-g.PhysBase < Page {
		return 0, 0, false
	}
	last := g.Size - g.PhysBase - Page
	next := g.PGD
	for shift := 39; shift >= 12; shift -= 9 {
		if next > last {
			return 0, 0, false
		}
		pos := g.PhysBase + next + ((va>>shift)&511)*8
		pte, ok := mem.ReadPTE(pos)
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
		if next > last || pte&required != required {
			return 0, 0, false
		}
		prot := uint64(Read)
		if pte&(writePTE|dirtyPTE) == writePTE|dirtyPTE {
			prot |= Write
		}
		if pte&execPTE != 0 {
			prot |= Exec
		}
		if access == 0 || access&^prot != 0 {
			return 0, 0, false
		}
		return g.PhysBase + next, prot, true
	}
	return 0, 0, false
}
