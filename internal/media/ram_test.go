package media

import (
	"bytes"
	"testing"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func replayMemory() (slabs [TestSlabs][]byte) {
	for i := range slabs {
		slabs[i] = bytes.Repeat([]byte{byte(i + 0x91)}, TestSlabSize)
	}
	return
}

func TestRAMMeasure(t *testing.T) {
	if n := unsafe.Sizeof(RAMTest{}); n > TestSlabSize {
		t.Fatalf("RAM test occupies %d bytes", n)
	}
	slabs := replayMemory()
	ram := new(RAMTest)
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			d := &requestLog{image: fixture(t, kind)}
			part := block.Part{System: kind, First: 3, Sectors: d.Sectors()}
			d.data = append(append(make([]byte, 3*sector), d.data...), make([]byte, 5*sector)...)
			d.ro = true
			src := new(Volume)
			if r := src.Mount(d, part, true); r != fs.OK {
				t.Fatal("source mount", r)
			}
			d.ops = nil
			var ticks uint64
			reads := -1
			clock := func() uint64 {
				if reads < 0 {
					reads = len(d.ops)
				}
				if reads == 0 || reads != len(d.ops) || ram.disk.source != nil {
					t.Fatal("source accessed in timed run", reads, len(d.ops))
				}
				ticks++
				return ticks
			}
			samples := 0
			r := ram.Measure(src, slabs, 4, testTime, clock, func(s Sample) {
				if s.Requests == 0 || s.Ticks != s.Requests || s.Device != (Traffic{}) {
					t.Fatalf("unexpected sample %+v", s)
				}
				samples++
			})
			if r != fs.OK || samples != 4 || d.writes != 0 || d.flushes != 0 || reads != len(d.ops) || ram.disk.source != nil {
				t.Fatalf("RAM measurement %v after %d samples, %d pages, %d reads, %d writes, %d flushes", r, samples, ram.disk.used, reads, d.writes, d.flushes)
			}
			for _, op := range d.ops {
				if op.op != 'r' || op.at < part.First || !block.Valid(part.Sectors, op.at-part.First, op.n) {
					t.Fatalf("source transfer %+v", op)
				}
			}
			if _, r = src.lookup([]byte(TestFile)); r != fs.NotFound || !src.ReadOnly() || src.Damaged() {
				t.Fatal("source changed", r)
			}
			t.Logf("%d replay pages, %d source reads", ram.disk.used, reads)
		})
	}
}

func TestRAMMeasureFailures(t *testing.T) {
	d := fixture(t, "NTFS")
	src := mount(t, d, "NTFS")
	ram := new(RAMTest)
	slabs := replayMemory()
	clock := func() uint64 { t.Fatal("timed pass attempted"); return 1 }
	if r := ram.Measure(src, slabs, 1, 0, nil, nil); r != fs.Unsupported {
		t.Fatal(r)
	}
	if r, left := src.Profile(1, 0, nil, nil); r != fs.Unsupported || left || src.clock != nil {
		t.Fatal(r, left)
	}
	for _, n := range []uint64{0, 5, ^uint64(0)} {
		if r := ram.Measure(src, slabs, n, 0, clock, nil); r != fs.TooLarge {
			t.Fatal(n, r)
		}
	}
	short := slabs
	short[3] = short[3][:TestSlabSize-1]
	if r := ram.Measure(src, short, 1, 0, clock, nil); r != fs.NoSpace {
		t.Fatal(r)
	}
	src.disk = &powerCut{image: d}
	if r := ram.Measure(src, slabs, 1, 0, clock, nil); r != fs.IOError || ram.disk.source != nil || src.Damaged() || d.writes != 0 || d.flushes != 0 {
		t.Fatal("source error", r, d.writes, d.flushes)
	}
	src.disk = d
	if _, r := src.HostIO(fs.HostPut, []byte(TestFile), 0, []byte("old"), testTime); r != fs.OK {
		t.Fatal(r)
	}
	w, f := d.writes, d.flushes
	if r := ram.Measure(src, slabs, 1, 0, clock, nil); r != fs.Exists || ram.disk.source != nil || d.writes != w || d.flushes != f {
		t.Fatal("source name collision", r)
	}
	src.damaged = true
	if r := ram.Measure(src, slabs, 1, 0, clock, nil); r != fs.ReadOnly {
		t.Fatal("damaged source", r)
	}
}

func TestReplayBoundsAndReset(t *testing.T) {
	const first = 3
	const n = 2*pageSize/sector + 3
	d := &requestLog{image: &image{data: bytes.Repeat([]byte{0x6a}, (first+n)*sector)}}
	r := replay{source: d, first: first, sectors: n, slabs: replayMemory()}
	b := bytes.Repeat([]byte{0x34}, pageSize)
	if !r.Write(0, b) || len(d.ops) != 0 {
		t.Fatal("full page overwrite", d.ops)
	}
	off := uint64(2*pageSize/sector - 1)
	if !r.Write(off, b[:3*sector]) || len(d.ops) != 2 || d.ops[1] != (transfer{'r', first + 2*pageSize/sector, 3 * sector}) {
		t.Fatal("short final page", d.ops)
	}
	want := bytes.Repeat([]byte{0x6a}, 5*sector)
	copy(want[sector:], b[:3*sector])
	got := make([]byte, len(want))
	if !r.Read(off-1, got) || !bytes.Equal(got, want) || r.Read(n-1, b) || r.Write(^uint64(0), b) || r.Write(1, b[:3]) {
		t.Fatal("bounds or neighbour corruption")
	}
	r.source = nil
	for i := range r.used {
		r.pair(i)[8] = 0
	}
	if !r.Read(off-1, got) || !bytes.Equal(got, bytes.Repeat([]byte{0x6a}, len(got))) || r.Read(0, got) || !r.full {
		t.Fatal("replay exposed an uninitialized page")
	}
	r = replay{source: d, sectors: pageSize / sector, used: TestSlabs * pairsPerSlab}
	if r.Read(0, b) || !r.full || d.writes != 0 || d.flushes != 0 {
		t.Fatal("replay overflow")
	}
}

func TestNativeRAMMeasure(t *testing.T) {
	if size := unsafe.Sizeof(NativeRAMTest{}); size > TestSlabSize {
		t.Fatal("RAM test size", size)
	}
	ram := new(NativeRAMTest)
	slabs := replayMemory()
	var ticks uint64
	clock := func() uint64 { ticks++; return ticks }
	for _, mib := range []uint64{1, 2, 3, 4, 4, 1} {
		seen := 0
		r := ram.Measure(slabs, mib, testTime, clock, func(s Sample) {
			if s.Ticks != s.Requests || s.Device != (Traffic{}) {
				t.Fatalf("sample %+v", s)
			}
			if seen < 2 && s.Requests*s.Unit != mib<<20 || seen >= 2 && (s.Requests != 256 || s.Unit != 4096) {
				t.Fatal("wrong workload", s)
			}
			seen++
		})
		if r != fs.OK || seen != 4 || ram.files.Damaged() || ram.files.ReadOnly() {
			t.Fatal("RAM measurement", mib, r, seen)
		}
		if _, r := ram.files.Stat([]byte(TestFile)); r != fs.NotFound {
			t.Fatal("cleanup", r)
		}
	}
	for _, mib := range []uint64{0, 5} {
		if r := ram.Measure(slabs, mib, testTime, clock, nil); r != fs.TooLarge {
			t.Fatal("test size", r)
		}
	}
	slabs[2] = nil
	if r := ram.Measure(slabs, 1, testTime, clock, nil); r != fs.NoSpace {
		t.Fatal("missing slab", r)
	}
}

func TestNativeRAMBounds(t *testing.T) {
	d := memoryDisk(replayMemory())
	u := make([]byte, 2*sector)
	d.Read(TestSlabSize/sector-1, u)
	if u[0] != 0x91 || u[sector] != 0x92 {
		t.Fatal("bad cross-slab read")
	}
	clear(u)
	if !d.Write(TestSlabSize/sector-1, u) || d[0][TestSlabSize-sector] != 0 || d[1][sector-1] != 0 || d[1][sector] != 0x92 {
		t.Fatal("bad cross-slab write")
	}
	if d.Write(d.Sectors()-1, u) || d.Read(^uint64(0), u) || d.Write(0, u[1:]) {
		t.Fatal("accepted invalid transfer")
	}
}
