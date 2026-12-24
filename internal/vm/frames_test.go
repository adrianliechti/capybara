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
