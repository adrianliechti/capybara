package vm

import (
	"math/rand/v2"
	"testing"
)

func TestMemoryLayout(t *testing.T) {
	var s Space
	if !s.Set(Base, 8<<30, 0, false) || !s.Set(Base, 128<<20, Read|Write, false) {
		t.Fatal("failed to reserve and commit sparse guest RAM")
	}
	if !s.Covers(Base, 8<<30) || s.Protection(Base+128<<20) != 0 || s.Gap(0, Page) != Base+8<<30 {
		t.Fatal("lost PROT_NONE reservation")
	}
	if !s.Set(Base+Page, Page, 0, true) || s.Gap(0, Page) != Base+Page || s.Covers(Base, 3*Page) {
		t.Fatal("incorrect gap after unmapping a page")
	}
	if !s.Uniform(Base+2*Page, 128<<20-2*Page) || s.Uniform(Base+2*Page, 128<<20) || s.Uniform(Base, Page*2) || s.Uniform(Base+Page, Page) {
		t.Fatal("incorrect extent of a region")
	}
	if s.Gap(Limit-Page, Page) != Limit-Page {
		t.Fatal("free hint ignored")
	}
	if s.Set(0x40000000, Page, 7, false) || s.Set(Base, Page-1, 1, false) ||
		s.Set(Limit-Page, 2*Page, 1, false) || s.Set(Base, ^uint64(0), 7, false) ||
		s.Set(Base, Page, 8, false) || Length(^uint64(0)) != 0 || Length(Page+1) != Page*2 {
		t.Fatal("accepted invalid range or protection")
	}
}

func TestRegionEdits(t *testing.T) {
	// Compare the sparse representation to a simple per-page model.
	var s Space
	const pages = 128
	var model [pages]uint64 // prot+1 for mapped pages, zero for holes
	r := rand.New(rand.NewPCG(12, 22))
	for step := 0; step < 10000; step++ {
		i := r.IntN(pages)
		j := i + 1 + r.IntN(pages-i)
		prot := r.Uint64N(8)
		remove := r.IntN(3) == 0
		if !s.Set(Base+uint64(i*Page), uint64((j-i)*Page), prot, remove) {
			t.Fatal("edit failed", step)
		}
		for k := i; k < j; k++ {
			model[k] = prot + 1
			if remove {
				model[k] = 0
			}
		}
		for k, expected := range model {
			addr := uint64(Base + k*Page)
			if s.Covers(addr, Page) != (expected > 0) || s.Protection(addr+Page-1) != max(expected, 1)-1 {
				t.Fatalf("step %d, page %d, want %d, got %+v", step, k, expected, s.regions[:s.count])
			}
		}
		for k := 1; k < s.count; k++ {
			a, b := s.regions[k-1], s.regions[k]
			if a.end > b.start || a.end == b.start && a.prot == b.prot {
				t.Fatal("unmerged or overlapping regions")
			}
		}
	}
}

func TestRegionLimit(t *testing.T) {
	var s Space
	for i := range s.regions {
		if !s.Set(uint64(Base+i*4*Page), 3*Page, Read, false) {
			t.Fatalf("region %d", i)
		}
	}
	if s.Set(Base+Page, Page, 0, true) || !s.Covers(Base, 3*Page) {
		t.Fatal("partial edit on overflow")
	}
}
