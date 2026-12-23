package vm

import "testing"

type guestMemory map[uint64]uint64

func (m guestMemory) ReadPTE(at uint64) (uint64, bool) {
	word, ok := m[at]
	return word, ok
}

// Walk resolves one address as the kernel does.
func (g GuestAddressSpace) Walk(m guestMemory, va, access uint64) (uint64, uint64, bool) {
	table, ok := g.Table(m, va)
	if !ok {
		return 0, 0, false
	}
	pte, _ := m.ReadPTE(table + (va>>12&511)*8)
	return g.Page(pte, access)
}

const (
	testVA  = 0x7fa491eabcde
	fullPTE = validPTE | readPTE | writePTE | execPTE | userPTE | accessedPTE | dirtyPTE
)

func guestTables() (GuestAddressSpace, guestMemory, [4]uint64) {
	g := GuestAddressSpace{RAMSize: 9 * Page, PhysicalBase: 3 * Page, PageTableRoot: Page}
	m := guestMemory{}
	var entries [4]uint64
	for i := range 4 {
		at := g.PhysicalBase + uint64(i+1)*Page + (testVA>>(39-9*i)&511)*8
		entries[i] = at
		m[at] = uint64(i+2)<<10 | validPTE
	}
	m[entries[3]] |= fullPTE
	return g, m, entries
}

func TestGuestPermissions(t *testing.T) {
	g, m, at := guestTables()
	// Test every low-byte permission combination. The VMM's PFN is
	// relative to the beginning of its physical memory, not RAM[0].
	for flags := uint64(0); flags <= 255; flags++ {
		m[at[3]] = 5<<10 | flags
		for _, access := range []uint64{Read, Write, Exec, Read | Write, 0, 8} {
			off, prot, ok := g.Walk(m, testVA, access)
			want := uint64(0)
			const required = validPTE | readPTE | userPTE | accessedPTE
			if flags&required == required {
				want |= Read
				if flags&(writePTE|dirtyPTE) == writePTE|dirtyPTE {
					want |= Write
				}
				if flags&execPTE != 0 {
					want |= Exec
				}
			}
			allowed := access != 0 && access&^want == 0
			if ok != allowed || ok && (off != 8*Page || prot != want) || !ok && (off != 0 || prot != 0) {
				t.Fatalf("flags %02x access %d: got %#x/%d/%t, want %d/%t", flags, access, off, prot, ok, want, allowed)
			}
		}
	}
}

func TestGuestWalkRejectsInvalidTables(t *testing.T) {
	g, m, entries := guestTables()
	for i, addr := range entries {
		pte := m[addr]
		delete(m, addr)
		if _, _, ok := g.Walk(m, testVA, Read); ok {
			t.Errorf("missing level %d", i)
		}
		for _, bad := range []uint64{0, pte &^ validPTE, 6<<10 | fullPTE, ^uint64(0), 1<<53 | validPTE} {
			m[addr] = bad
			if _, _, ok := g.Walk(m, testVA, Read); ok {
				t.Errorf("level %d accepted %#x", i, bad)
			}
		}
		if i < 3 {
			for _, flag := range []uint64{readPTE, writePTE, execPTE} {
				m[addr] = pte | flag
				if _, _, ok := g.Walk(m, testVA, Read); ok {
					t.Errorf("large mapping at level %d", i)
				}
			}
		}
		m[addr] = pte
	}
	for _, invalid := range []GuestAddressSpace{
		{}, {RAMSize: Page - 1}, {g.RAMSize, g.PhysicalBase + 1, g.PageTableRoot}, {g.RAMSize, g.PhysicalBase, g.PageTableRoot + 1},
		{g.RAMSize, g.RAMSize, g.PageTableRoot}, {g.RAMSize, g.PhysicalBase, g.RAMSize}, {g.RAMSize - 1, g.PhysicalBase, g.PageTableRoot},
		{g.RAMSize, ^uint64(Page - 1), g.PageTableRoot}, {g.RAMSize, g.PhysicalBase, ^uint64(Page - 1)},
	} {
		if _, _, ok := invalid.Walk(m, testVA, Read); ok {
			t.Errorf("accepted invalid %#v", invalid)
		}
	}
	if _, _, ok := g.Walk(m, 1<<48|testVA, Read); ok {
		t.Fatal("aliased a noncanonical address")
	}
}
