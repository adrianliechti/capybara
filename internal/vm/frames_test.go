package vm

import (
	"math/rand/v2"
	"testing"
)

func testFrames(n int) *Frames {
	f := new(Frames)
	f.Init(1<<30, make([]Block, n))
	f.Add(1<<30, 1<<30+uint64(n)*BlockSize)
	return f
}

func TestFramesReserve(t *testing.T) {
	f := new(Frames)
	f.Init(1<<30, make([]Block, 8))
	f.Add(1<<30+Page, 1<<30+3*BlockSize+Page) // only two whole blocks
	f.Add(1<<30+2*BlockSize, 1<<40)           // overlaps, and ends after the last
	if got := f.Total(); got != 7*BlockSize || f.Free() != got {
		t.Fatalf("total %d, free %d", got, f.Free())
	}
	if f.Contains(1<<30) || !f.Contains(1<<30+BlockSize) || f.Contains(0) || f.Contains(1<<30+8*BlockSize) {
		t.Fatal("wrong bounds")
	}
	if got := f.Block(); got != 1<<30+3*BlockSize { // added last
		t.Fatalf("first block %#x", got)
	}
}

func TestFramesRandom(t *testing.T) {
	f := testFrames(6)
	r := rand.New(rand.NewPCG(1, 2))
	pages, blocks := map[uint64]bool{}, map[uint64]bool{}
	for range 200000 {
		grow := r.IntN(2) == 0
		if len(pages) > 2500 {
			grow = false
		}
		switch {
		case grow && r.IntN(100) == 0:
			if addr := f.Block(); addr != 0 {
				if blocks[addr] || addr%BlockSize != 0 {
					t.Fatalf("block %#x", addr)
				}
				blocks[addr] = true
			}
		case grow:
			n := 1
			if r.IntN(250) == 0 {
				n += r.IntN(BlockPages)
			}
			if addr := f.PageRun(n); addr != 0 {
				for j := range n {
					at := addr + uint64(j)*Page
					if pages[at] || blocks[at&^(BlockSize-1)] {
						t.Fatalf("page %#x is in use", at)
					}
					pages[at] = true
				}
			}
		case r.IntN(20) == 0:
			for addr := range blocks {
				if !f.ReleaseBlock(addr) || f.ReleaseBlock(addr) {
					t.Fatalf("release of block %#x", addr)
				}
				delete(blocks, addr)
				break
			}
		default:
			for addr := range pages {
				if !f.ReleasePage(addr) || f.ReleasePage(addr) {
					t.Fatalf("release of page %#x", addr)
				}
				delete(pages, addr)
				break
			}
		}
		if want := f.Total() - uint64(len(pages))*Page - uint64(len(blocks))*BlockSize; f.Free() != want {
			t.Fatalf("free %d, want %d", f.Free(), want)
		}
	}
	for addr := range pages {
		f.ReleasePage(addr)
	}
	for addr := range blocks {
		f.ReleaseBlock(addr)
	}
	// Everything is whole again.
	if f.Free() != f.Total() || f.Run(6) != 1<<30 || f.Page() != 0 || f.Block() != 0 {
		t.Fatal("fragmented after releasing everything")
	}
}

func TestPageRun(t *testing.T) {
	f := testFrames(1)
	if f.PageRun(0) != 0 || f.PageRun(-1) != 0 || f.PageRun(BlockPages+1) != 0 || f.Free() != BlockSize {
		t.Fatal("invalid page count")
	}
	start := f.PageRun(53)
	if start == 0 || f.PageRun(BlockPages-53) != start+53*Page || f.Free() != 0 {
		t.Fatal("did not fill partial block")
	}
	// Neither hole alone has 101 pages. The larger spans three bitmap words.
	for i := 0; i < BlockPages; i++ {
		if i < 7 || i >= 53 && i < 153 {
			if !f.ReleasePage(start + uint64(i)*Page) {
				t.Fatal("missing page", i)
			}
		}
	}
	if f.PageRun(101) != 0 || f.Free() != 107*Page || f.PageRun(100) != start+53*Page || f.PageRun(7) != start {
		t.Fatal("fragmented allocation")
	}
	for i := range uint64(BlockPages) {
		if !f.ReleasePage(start + i*Page) {
			t.Fatal("failed to release page", i)
		}
	}
	if f.Free() != BlockSize || f.PageRun(BlockPages) != start || !f.ReleaseBlock(start) {
		t.Fatal("whole block was not restored")
	}
}

// The kernel splits a block into pages when a program releases a part of it.
func TestFramesSplit(t *testing.T) {
	f := testFrames(1)
	at := f.Block()
	if f.ReleaseBlock(at+Page) || f.ReleasePage(at+1) || f.ReleasePage(0) {
		t.Fatal("released an invalid address")
	}
	for i := range uint64(BlockPages) {
		if !f.ReleasePage(at + i*Page) {
			t.Fatal("page", i)
		}
		if i == 5 && (f.ReleaseBlock(at) || f.Page() != at || !f.ReleasePage(at)) {
			t.Fatal("wrong state of a split block")
		}
	}
	if f.Block() != at {
		t.Fatal("split block did not become whole")
	}
}

// Page batches may stop at a bitmap boundary or at an occupied page.
// Releasing one part must not free a neighbor that is still in use.
func TestFrameBatches(t *testing.T) {
	f := testFrames(3)
	for _, n := range []int{-1, 0} {
		if addr, got := f.PageBatch(n); addr != 0 || got != 0 || f.Free() != f.Total() {
			t.Fatal(addr, got)
		}
	}
	rng := rand.New(rand.NewPCG(9, 77))
	var live [3 * BlockPages]bool
	left := len(live)
	for pass := range 100 {
		for left > 0 {
			limit := 1 + rng.IntN(128)
			if pass == 0 {
				limit = 64
			}
			addr, n := f.PageBatch(limit)
			if addr%Page != 0 || n < 1 || n > min(limit, left) || pass == 0 && n != 64 {
				t.Fatalf("requested %d, got %#x, %d", limit, addr, n)
			}
			for i := range n {
				at := addr + uint64(i)*Page
				if !f.Contains(at) || live[(at-(1<<30))/Page] {
					t.Fatalf("bad page %#x", at)
				}
				live[(at-(1<<30))/Page] = true
			}
			left -= n
			if f.Free() != uint64(left)*Page {
				t.Fatal("bad allocation count")
			}
		}
		if at, n := f.PageBatch(64); at != 0 || n != 0 {
			t.Fatal("unaccounted free page")
		}
		for i := range live {
			if pass == 99 || rng.IntN(3) == 0 {
				if !f.ReleasePage(1<<30 + uint64(i)*Page) {
					t.Fatal("missing page", i)
				}
				live[i] = false
				left++
			}
		}
		if f.Free() != uint64(left)*Page {
			t.Fatal("bad release count")
		}
	}
	if f.Run(3) != 1<<30 {
		t.Fatal("batches prevented block reuse")
	}
}

// Every way of taking a free block must revoke a cached address,
// including a request for only one page out of that block.
func TestSpareReclaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		take func(*Frames) uint64
	}{
		{"block", (*Frames).Block},
		{"run", func(f *Frames) uint64 { return f.Run(2) }},
		{"page", (*Frames).Page},
		{"batch", func(f *Frames) uint64 { at, _ := f.PageBatch(32); return at }},
		{"pages", func(f *Frames) uint64 { return f.PageRun(64) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testFrames(2)
			second, first := f.Lend(1), f.Lend(0)
			if first == 0 || second == 0 || first == second || f.Lend(2) != 0 || f.Lend(0) != first || f.Free() != 2*BlockSize {
				t.Fatal("spare used allocator capacity")
			}
			if f.ReleaseBlock(first) || f.ReleasePage(second) {
				t.Fatal("spare treated as allocated")
			}
			if got := tc.take(f); got != first || f.Spare(0) != 0 {
				t.Fatal("lost allocation or stale spare", got, first, f.Spare(0))
			}
			if tc.name == "run" {
				if f.Spare(1) != 0 || f.Free() != 0 {
					t.Fatal("second block in run still cached")
				}
			} else if f.Spare(1) != second {
				t.Fatal("unrelated spare reclaimed")
			}
		})
	}
}

func TestSpareReuse(t *testing.T) {
	f := testFrames(1)
	for round := range 4 * SpareBlocks {
		slot := round % SpareBlocks
		cache := f.Lend(slot)
		if cache == 0 || f.Page() != cache || f.Spare(slot) != 0 || f.Lend(slot) != 0 {
			t.Fatal("partial block available to cache", round)
		}
		if !f.ReleasePage(cache) || f.Spare(slot) != 0 || f.Free() != BlockSize {
			t.Fatal("stale data returned with free block", round)
		}
	}
}

// Borrow every slot, leaving space for unrelated allocations at the
// front. Under pressure even the final loan must be reclaimable.
func TestSparePressure(t *testing.T) {
	const n = SpareBlocks + 2
	f := testFrames(n)
	var slots [SpareBlocks]uint64
	for i := range slots {
		slots[i] = f.Lend(i)
		if slots[i] == 0 || f.Free() != n*BlockSize {
			t.Fatal("missing loan or charged memory", i)
		}
	}
	page, block := f.Page(), f.Block()
	if page == 0 || block == 0 {
		t.Fatal("lost free space")
	}
	for i, address := range slots {
		if f.Spare(i) != address {
			t.Fatal("evicted while unused blocks were free", i)
		}
	}
	if !f.ReleasePage(page) || !f.ReleaseBlock(block) || f.Run(n) != f.base || f.Free() != 0 {
		t.Fatal("could not reclaim whole run")
	}
	for i := range slots {
		if f.Spare(i) != 0 || f.Lend(i) != 0 {
			t.Fatal("stale address after reclaim", i)
		}
	}
	// The empty list lost its tail. Rebuild it in a different order.
	for i := range n {
		if !f.ReleaseBlock(f.base + uint64(i)*BlockSize) {
			t.Fatal("release", i)
		}
	}
	last := f.Lend(0)
	if last == 0 || f.PageRun(1) == last || f.Spare(0) != last {
		t.Fatal("wrong tail after refill")
	}
}
