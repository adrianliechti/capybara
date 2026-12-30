package block

import "testing"

type moves struct {
	Span
	sector uint64
	write  bool
	count  int
}

func (m *moves) Move(sector uint64, data []byte, write bool) bool {
	m.sector, m.write = sector, write
	m.count++
	return true
}

func TestSpan(t *testing.T) {
	var d moves
	b := make([]byte, 2*SectorSize)
	if d.Read(0, b) || d.Whole(0, b, false) || d.Sectors() != 0 {
		t.Fatal("a disk that is not there has sectors")
	}
	d.Init(&d, 100, false)
	d.Narrow(40)
	if d.Sectors() != 60 || d.Size() != 100 || d.First() != 40 {
		t.Fatal("wrong size", d.Sectors(), d.Size(), d.First())
	}
	for _, tc := range []struct {
		do     func() bool
		ok     bool
		sector uint64
		write  bool
	}{
		{func() bool { return d.Read(0, b) }, true, 40, false},
		{func() bool { return d.Write(58, b) }, true, 98, true},
		{func() bool { return d.Write(59, b) }, false, 0, false},
		{func() bool { return d.Read(^uint64(0)-39, b) }, false, 0, false},
		{func() bool { return d.Whole(0, b, true) }, true, 0, true},
		{func() bool { return d.Whole(98, b, false) }, true, 98, false},
		{func() bool { return d.Whole(99, b, false) }, false, 0, false},
		{func() bool { return d.Read(0, b[:100]) }, false, 0, false},
	} {
		before := d.count
		if ok := tc.do(); ok != tc.ok || (d.count != before) != ok || ok && (d.sector != tc.sector || d.write != tc.write) {
			t.Errorf("got %t, sector %d, write %t instead of %+v", ok, d.sector, d.write, tc)
		}
	}
	d.Init(&d, 100, true)
	if count := d.count; d.First() != 0 || d.Write(0, b) || d.Whole(0, b, true) || d.count != count || !d.Read(0, b) {
		t.Fatal("read-only disk")
	}
	d.Narrow(200)
	if d.Sectors() != 0 || d.Read(0, b) {
		t.Fatal("nothing should be left")
	}
}

type limitedDisk struct {
	Span
	calls []partRequest
	fail  int
}

type partRequest struct {
	sector uint64
	size   int
	write  bool
}

func (d *limitedDisk) Move(sector uint64, b []byte, write bool) bool {
	d.calls = append(d.calls, partRequest{sector, len(b), write})
	return len(d.calls) != d.fail
}

func TestTransferLimit(t *testing.T) {
	var d limitedDisk
	d.Init(&d, 800, false)
	d.Narrow(80)
	b := make([]byte, MaxBatch)
	// Reject the whole range, even if the first request would fit.
	if d.SetLimit(SectorSize-1) || d.WriteBatch(209, b) || d.Write(0, b) ||
		d.WriteBatch(0, b[:len(b)-1]) || d.WriteBatch(0, make([]byte, len(b)+SectorSize)) || len(d.calls) != 0 {
		t.Fatal("accepted invalid transfer", d.calls)
	}
	if !d.WriteBatch(208, b) || len(d.calls) != 4 || d.calls[3] != (partRequest{672, MaxTransfer, true}) {
		t.Fatal("ordinary transfer limit", d.calls)
	}
	d.calls = nil
	if !d.SetLimit(^uint32(0)) || !d.WriteBatch(208, b) || len(d.calls) != 1 || d.calls[0] != (partRequest{288, len(b), true}) {
		t.Fatal("single batch", d.calls)
	}
	// The driver reports a segment size that is not a sector multiple.
	d.calls = nil
	if !d.SetLimit(3*SectorSize+1) || !d.Read(4, b[:5*SectorSize]) || !d.Whole(1, b[:SectorSize], true) ||
		len(d.calls) != 3 || d.calls[0] != (partRequest{84, 3 * SectorSize, false}) ||
		d.calls[1] != (partRequest{87, 2 * SectorSize, false}) || d.calls[2] != (partRequest{1, SectorSize, true}) {
		t.Fatal("split or raw request", d.calls)
	}
	d.calls = nil
	d.fail = 2
	if d.WriteBatch(0, b) || len(d.calls) != 2 || d.calls[1] != (partRequest{83, 3 * SectorSize, true}) {
		t.Fatal("continued after failed transfer", d.calls)
	}
	d.calls = nil
	d.Init(&d, 800, true)
	if d.WriteBatch(0, b) || len(d.calls) != 0 {
		t.Fatal("read-only batch")
	}
}

func TestReadBatchLimit(t *testing.T) {
	var d limitedDisk
	d.Init(&d, 800, true)
	d.Narrow(80)
	b := make([]byte, MaxBatch)
	if d.Read(0, b) || d.ReadBatch(209, b) || d.ReadBatch(0, b[1:]) ||
		d.ReadBatch(^uint64(0), b) || d.ReadBatch(0, make([]byte, len(b)+SectorSize)) || len(d.calls) != 0 {
		t.Fatal("accepted invalid read", d.calls)
	}
	if !d.SetLimit(MaxBatch) || !d.ReadBatch(208, b) || len(d.calls) != 1 ||
		d.calls[0] != (partRequest{288, len(b), false}) {
		t.Fatal("read-only batch at partition end", d.calls)
	}
	d.calls = nil
	d.fail = 2
	if !d.SetLimit(MaxTransfer+1) || d.ReadBatch(0, b) || len(d.calls) != 2 ||
		d.calls[1] != (partRequest{80 + MaxTransfer/SectorSize, MaxTransfer, false}) {
		t.Fatal("continued after failed read", d.calls)
	}
}
