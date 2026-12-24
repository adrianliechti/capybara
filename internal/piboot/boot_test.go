package piboot

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func TestRAMDisk(t *testing.T) {
	d := new(RAMDisk)
	last := d.Sectors() - 1
	sector := bytes.Repeat([]byte{0xab}, block.SectorSize)
	got := make([]byte, len(sector))
	if !d.Write(last, sector) || !d.Read(last, got) || !bytes.Equal(got, sector) {
		t.Fatal("last sector failed")
	}
	for _, tc := range []struct {
		start uint64
		size  int
	}{{0, 0}, {0, 1}, {0, block.MaxTransfer + block.SectorSize}, {last, 1024}, {last + 1, 512}, {^uint64(0), 512}} {
		buf := make([]byte, tc.size)
		if d.Read(tc.start, buf) || d.Write(tc.start, buf) {
			t.Errorf("invalid transfer succeeded: %+v", tc)
		}
	}
	var v fs.Volume
	for range 2 {
		if v.Format(d) != fs.OK || v.Mounted() || v.Mount(d, make([]byte, fs.Memory)) != fs.OK {
			t.Fatal("failed to format and mount")
		}
		if _, err := v.Read([]byte("note")); err != fs.NotFound {
			t.Fatal("format left a stale entry", err)
		}
		if err := v.Write([]byte("note"), sector, false); err != fs.OK {
			t.Fatal(err)
		}
	}
}
