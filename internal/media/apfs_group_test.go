package media

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

const pageStride = 8 + fs.HostPageSize

func pageWrites(pages ...uint64) []byte {
	b := make([]byte, len(pages)*pageStride)
	for i, page := range pages {
		entry := b[i*pageStride:][:pageStride]
		put64(entry, page*pageSize)
		for j := 8; j < len(entry); j++ {
			entry[j] = byte(mix(uint64(j) + page*pageSize))
		}
	}
	return b
}

func TestAPFSWriteGroup(t *testing.T) {
	v, d, path, model := fragmentedAPFS(t)
	b := pageWrites(0, 1, 4, 38, 76, 184, 989, 1023)
	initial, flushes := v.ap.xid, d.flushes
	for _, bad := range [][]byte{nil, b[:pageStride], b[:len(b)-1], pageWrites(1, 1), pageWrites(2, 1), pageWrites(0, 1024),
		pageWrites(make([]uint64, fs.HostPageLimit+1)...)} {
		if n, r := v.HostIO(fs.HostWritePages, path, 0, bad, testTime); n != 0 || r != fs.Unsupported {
			t.Fatal("invalid packet", len(bad), n, r)
		}
	}
	for _, off := range []uint64{0, 1, 4*pageSize - 1, ^uint64(0) - 15, ^uint64(0) - pageSize + 1} {
		bad := bytes.Clone(b)
		put64(bad[pageStride:], off)
		if n, r := v.HostIO(fs.HostWritePages, path, 0, bad, testTime); n != 0 || r != fs.Unsupported {
			t.Fatal("invalid offset", off, n, r)
		}
	}
	if _, r := v.HostIO(fs.HostWritePages, path, 1, b, testTime); r != fs.Unsupported {
		t.Fatal("extra offset", r)
	}
	if v.ap.xid != initial || d.flushes != flushes || v.ReadOnly() {
		t.Fatal("invalid group changed the disk")
	}
	for i := range 400 {
		var pages [fs.HostPageLimit]uint64
		n := 2 + i%(len(pages)-1)
		for j := range n {
			pages[j] = (uint64(i)*157 + uint64(j)*79) % 1024
		}
		slices.Sort(pages[:n])
		b = pageWrites(pages[:n]...)
		for j, page := range pages[:n] {
			part := b[j*pageStride+8 : (j+1)*pageStride]
			put64(part, uint64(i+1))
			copy(model[page*pageSize:], part)
		}
		if i%61 == 0 {
			v.invalidate()
		}
		if got, r := v.HostIO(fs.HostWritePages, path, 0, b, testTime+uint64(i)); got != len(b) || r != fs.OK {
			t.Fatal("group", i, got, r)
		}
		if d.flushes != flushes+2*(i+1) || v.ap.xid != initial+uint64(i)+1 {
			t.Fatal("expected exactly one checkpoint", i)
		}
		if i%47 == 0 || i == 399 {
			cold := mount(t, d, "APFS")
			var check [64 << 10]byte
			for at := 0; at < len(model); at += len(check) {
				got, r := cold.HostIO(fs.HostRead, path, uint64(at), check[:], 0)
				if got != len(check) || r != fs.OK || !bytes.Equal(check[:], model[at:at+len(check)]) {
					t.Fatal("readback", i, at, r)
				}
			}
		}
	}
	if out := os.Getenv("MEDIA_APFS_OUT"); out != "" {
		if err := os.WriteFile(filepath.Join(out, "APFS-grouped.out"), d.data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "APFS-grouped.expected"), model, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, r := v.HostIO(fs.HostUnlink, path, 0, nil, testTime+1000); r != fs.OK {
		t.Fatal("delete", r)
	}
	if _, r := mount(t, d, "APFS").lookup(path); r != fs.NotFound {
		t.Fatal("removal", r)
	}
}

func TestAPFSGroupPowerCut(t *testing.T) {
	if testing.Short() {
		t.Skip("every sector of a multi-page update")
	}
	base, img, path, model := fragmentedAPFS(t)
	d := &powerCut{image: img, before: map[uint64][sector]byte{}, cut: 1 << 30}
	pages := []uint64{0, 1, 4, 38, 76, 184, 989, 1023}
	data := pageWrites(pages...)
	v := new(Volume)
	attempt := func() (int, fs.Result) {
		*v = *base
		v.disk = d
		return v.HostIO(fs.HostWritePages, path, 0, data, testTime+3000)
	}
	if n, r := attempt(); n != len(data) || r != fs.OK || d.steps != len(d.before)+2 {
		t.Fatal("initial group", n, r, d.steps)
	}
	steps := d.steps
	d.restore()
	for _, tear := range []int{0, 137, sector - 1} {
		for cut := 1; cut <= steps; cut++ {
			d.tear, d.cut = tear, cut
			if n, r := attempt(); n != 0 || r != fs.IOError || !v.ReadOnly() || !v.Damaged() {
				t.Fatal(tear, cut, n, r)
			}
			*v = Volume{}
			if r := v.Mount(img, base.Part(), false); r != fs.OK || v.ReadOnly() {
				t.Fatal("mount", cut, tear, r)
			}
			if v.ap.xid != base.ap.xid && v.ap.xid != base.ap.xid+1 {
				t.Fatal("unexpected checkpoint", v.ap.xid)
			}
			var got [pageSize]byte
			for i, page := range pages {
				at := page * pageSize
				want := model[at : at+pageSize]
				if v.ap.xid == base.ap.xid+1 {
					want = data[i*pageStride+8 : (i+1)*pageStride]
				}
				if n, r := v.HostIO(fs.HostRead, path, at, got[:], 0); n != pageSize || r != fs.OK || !bytes.Equal(got[:], want) {
					t.Fatal("mixed update", tear, cut, page, n, r)
				}
			}
			d.restore()
		}
	}
	t.Logf("checked %d interruptions", steps*3)
}

// Use the same 256 shuffled pages as BenchmarkMediaIO. Count payload
// bytes only. Even the largest group waits for both ordering barriers.
func BenchmarkAPFSWriteGroup(b *testing.B) {
	for _, count := range []int{1, 2, 4, 8, 16, 32} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			d := fixture(b, "APFS")
			v := mount(b, d, "APFS")
			path := []byte("profile")
			model := make([]byte, 4<<20)
			for at := 0; at < len(model); at += 64 << 10 {
				op := uint64(fs.HostAppend)
				if at == 0 {
					op = fs.HostCreate
				}
				if _, r := v.HostIO(op, path, 0, model[at:at+(64<<10)], testTime); r != fs.OK {
					b.Fatal(r)
				}
			}
			order := order(0x67545)
			groups := make([][]byte, len(order)/count)
			for i := range groups {
				pages := make([]uint64, count)
				for j := range pages {
					pages[j] = scatteredPage(uint64(order[i*count+j]), 4)
				}
				slices.Sort(pages)
				groups[i] = pageWrites(pages...)
			}
			v.invalidate()
			d.writes, d.flushes = 0, 0
			b.SetBytes(int64(count * pageSize))
			b.ReportAllocs()
			i := 0
			for b.Loop() {
				g := groups[i%len(groups)]
				for j := range count {
					put64(g[j*pageStride+8:], uint64(i+1))
				}
				op, off, data := uint64(fs.HostWritePages), uint64(0), g
				if count == 1 {
					op, off, data = fs.HostWrite, u64(g), g[8:]
				}
				if n, r := v.HostIO(op, path, off, data, testTime+uint64(i)); n != len(data) || r != fs.OK {
					b.Fatal(i, n, r)
				}
				i++
			}
			if d.flushes != 2*i {
				b.Fatal(d.flushes, i)
			}
			b.ReportMetric(float64(d.flushes)/float64(count*i), "flushes/page")
			b.ReportMetric(float64(d.writes)/float64(count*i), "writes/page")
			for _, g := range groups[:min(i, len(groups))] {
				for j := range count {
					rec := g[j*pageStride:][:pageStride]
					copy(model[u64(rec):], rec[8:])
				}
			}
			v = mount(b, d, "APFS")
			var buf [64 << 10]byte
			for at := 0; at < len(model); at += len(buf) {
				if n, r := v.HostIO(fs.HostRead, path, uint64(at), buf[:], 0); n != len(buf) || r != fs.OK || !bytes.Equal(buf[:], model[at:at+len(buf)]) {
					b.Fatal("remount", i, at, r)
				}
			}
		})
	}
}
