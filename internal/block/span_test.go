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
