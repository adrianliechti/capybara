package media

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media/testdata"
)

type sparseDisk struct {
	size  uint64
	pages map[uint64][]byte
}

func (d *sparseDisk) Sectors() uint64                { return d.size / sector }
func (d *sparseDisk) ReadOnly() bool                 { return false }
func (d *sparseDisk) Flush() bool                    { return true }
func (d *sparseDisk) Read(at uint64, b []byte) bool  { return d.transfer(at, b, false) }
func (d *sparseDisk) Write(at uint64, b []byte) bool { return d.transfer(at, b, true) }
func (d *sparseDisk) transfer(at uint64, b []byte, write bool) bool {
	if !block.Valid(d.Sectors(), at, len(b)) {
		return false
	}
	at *= sector
	for len(b) > 0 {
		base := at &^ (pageSize - 1)
		off := at - base
		n := min(uint64(len(b)), pageSize-off)
		page := d.pages[base]
		if write {
			if page == nil {
				page = make([]byte, pageSize)
				d.pages[base] = page
			}
			copy(page[off:], b[:n])
		} else if page == nil {
			clear(b[:n])
		} else {
			copy(b[:n], page[off:])
		}
		b, at = b[n:], at+n
	}
	return true
}

func (d *sparseDisk) save(t *testing.T, dir, name string, want []byte) {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, name+".out"))
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Truncate(int64(d.size)); err != nil {
		t.Fatal(err)
	}
	for at, b := range d.pages {
		if _, err := file.WriteAt(b, int64(at)); err != nil {
			t.Fatal(err)
		}
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".expected"), want, 0600); err != nil {
		t.Fatal(err)
	}
}

// Exercise a fresh Apple-formatted 64 GiB container without allocating
// 64 GiB. Relocate a data extent to the far side of a CIB boundary, then
// overwrite it and verify that the distant allocation is retired too.
func TestAPFSLarge(t *testing.T) {
	d := &sparseDisk{pages: map[uint64][]byte{}}
	mediaimage.Pages(t, "apfs-64g", func(size uint64) { d.size = size }, func(at uint64, b []byte) { d.pages[at] = bytes.Clone(b) })
	v := new(Volume)
	remount := func() {
		t.Helper()
		*v = Volume{}
		if r := v.Mount(d, block.Part{System: "APFS", Sectors: d.Sectors()}, false); r != fs.OK || v.ReadOnly() {
			t.Fatalf("mount %v, write eligibility %v", r, v.apPrepare())
		}
	}
	remount()
	if v.bytes != 64<<30 || u64(v.ap.edit.sm[64:]) != 5 {
		t.Fatal("wrong geometry")
	}
	path := []byte("large")
	data := bytes.Repeat([]byte{11}, pageSize)
	if _, r := v.HostIO(fs.HostPut, path, 0, data, testTime); r != fs.OK {
		t.Fatal(r)
	}
	f, r := v.lookup(path)
	if r != fs.OK {
		t.Fatal(r)
	}
	if r = v.apBegin(testTime); r != fs.OK {
		t.Fatal(r)
	}
	const far = (33 << 30) / pageSize
	c := &v.ap.edit.files
	_, val := c.item(c.find(f.id, apExtentRecord))
	if r = v.apRetire(u64(val[8:]), 1); r != fs.OK {
		t.Fatal(r)
	}
	if r = v.zones.add(far, 1); r != fs.OK {
		t.Fatal(r)
	}
	put64(val[8:], far)
	v.stage(far*pageSize, data, payload)
	if r = v.finish(fs.OK); r != fs.OK {
		t.Fatal(r)
	}
	remount()
	if b, r := v.Read(path); r != fs.OK || !bytes.Equal(b, data) {
		t.Fatal("read beyond 32 GiB", r)
	}
	if out := os.Getenv("MEDIA_APFS_OUT"); out != "" {
		d.save(t, out, "APFS-large", data)
	}
	for i := range 5 {
		data[i]++
		if _, r := v.HostIO(fs.HostWrite, path, uint64(i), data[i:i+1], testTime); r != fs.OK {
			t.Fatal(r)
		}
	}
	remount()
	if v.zones.overlaps(far, 1) {
		t.Fatal("distant allocation was not freed")
	}
	if b, r := v.Read(path); r != fs.OK || !bytes.Equal(b, data) {
		t.Fatal("reread after retiring allocation", r)
	}
	if out := os.Getenv("MEDIA_APFS_OUT"); out != "" {
		d.save(t, out, "APFS-reused", data)
	}
}
