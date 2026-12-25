package media

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Interleave MFT growth with nonresident user data and directory indexes.
// Growing by one record per allocation can exhaust the space for the
// MFT's own runlist while most of the disk is still free.
func TestNTFSMasterGrowth(t *testing.T) {
	if testing.Short() {
		t.Skip("large directory population")
	}
	d := fixture(t, "NTFS")
	out := os.Getenv("MEDIA_IMAGES")
	if out != "" {
		b, err := os.ReadFile(filepath.Join(out, "ntfs.img"))
		if err != nil {
			t.Fatal(err)
		}
		d = &image{data: b}
	}
	v := mount(t, d, "NTFS")
	const count = 720
	data := func(i int) []byte { return bytes.Repeat([]byte{byte(i), byte(i >> 8)}, 2048) }
	name := func(i int) []byte { return []byte(fmt.Sprintf("d%02d/file-%03d", i/60, i)) }
	for i := 0; i < count; i++ {
		if i%60 == 0 {
			if _, r := v.HostIO(fs.HostMkdir, []byte(fmt.Sprintf("d%02d", i/60)), 0, nil, testTime); r != fs.OK {
				t.Fatal("mkdir", i, r)
			}
		}
		if _, r := v.HostIO(fs.HostCreate, name(i), 0, data(i), testTime); r != fs.OK {
			t.Fatalf("file %d: %v", i, r)
		}
		if i%110 == 0 {
			v = mount(t, d, "NTFS")
		}
	}
	v = mount(t, d, "NTFS")
	var master ntFile
	if r := v.ntGet(0, &master); r != fs.OK || v.ReadOnly() {
		t.Fatal("remount", r)
	}
	a := master.attr(ntData)
	s := ntRuns{pairs: a[u16(a[32:]):]}
	runs := 0
	for {
		_, n, r := s.next(v.nt.count)
		if r != fs.OK {
			t.Fatal("MFT run", r)
		}
		if n == 0 {
			break
		}
		runs++
	}
	if runs > 64 {
		t.Fatalf("MFT split into %d runs for %d files", runs, count)
	}
	t.Logf("%d files, %d MFT extents", count, runs)
	for i := count - 1; i >= 0; i-- {
		b, r := v.Read(name(i))
		if r != fs.OK || !bytes.Equal(b, data(i)) {
			t.Fatalf("file %d read %d: %v", i, len(b), r)
		}
	}
	if out != "" {
		if err := os.WriteFile(filepath.Join(out, "ntfs.mft"), d.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// An overwrite updates both copies of FILE_NAME without rebuilding the
// directory. Hit the resident root, then every key in a split tree,
// including separators. Cold-read the whole index after each edit.
func TestNTFSUpdateKeys(t *testing.T) {
	d := fixture(t, "NTFS")
	v := mount(t, d, "NTFS")
	if _, r := v.HostIO(fs.HostMkdir, []byte("many"), 0, nil, testTime); r != fs.OK {
		t.Fatal(r)
	}
	dir, r := v.lookup([]byte("many"))
	if r != fs.OK {
		t.Fatal(r)
	}
	name := func(i int) []byte { return []byte(fmt.Sprintf("many/item-%03d", i)) }
	check := func(count int, sizes []int) []byte {
		t.Helper()
		var m ntFile
		if r := v.ntGet(dir.id, &m); r != fs.OK {
			t.Fatal(r)
		}
		if r := v.ntWalkDir(dir.id, &m, nil, nil); r != fs.OK || v.nt.index.n != count {
			t.Fatalf("index %d/%d: %v", v.nt.index.n, count, r)
		}
		for i := range count {
			e := v.nt.index.key(i)
			key := e[16 : 16+u16(e[10:])]
			var file ntFile
			if r := v.ntGet(u64(e), &file); r != fs.OK || !bytes.Equal(key, file.attr(ntName).value()) || u64(key[48:]) != uint64(sizes[i]) {
				t.Fatalf("stale key %d, size %d, expected %d: %v", i, u64(key[48:]), sizes[i], r)
			}
		}
		a := m.attr(ntIndex)
		if count == 1 {
			if a != nil {
				t.Fatal("expected a resident root")
			}
			return nil
		}
		if a == nil || a.size() < uint64(3*v.nt.indexSize) {
			t.Fatal("expected a split directory")
		}
		b := make([]byte, a.size())
		if r := v.ntAccess(a, 0, b, 0); r != fs.OK {
			t.Fatal(r)
		}
		return b
	}
	sizes := make([]int, 96)
	for i := range sizes {
		if _, r := v.HostIO(fs.HostCreate, name(i), 0, nil, testTime); r != fs.OK {
			t.Fatal(i, r)
		}
		if i != 0 && i+1 != len(sizes) {
			continue
		}
		prev := check(i+1, sizes)
		for j := 0; j <= i; j++ {
			sizes[j] += 701 + j
			data := bytes.Repeat([]byte{byte(j)}, sizes[j])
			if _, r := v.HostIO(fs.HostPut, name(j), 0, data, testTime+uint64(j+1)*1000); r != fs.OK {
				t.Fatal(j, r)
			}
			v.invalidate()
			next := check(i+1, sizes)
			blocks := 0
			if len(prev) != len(next) {
				t.Fatal("index was resized")
			}
			for at := 0; at < len(prev); at += v.nt.indexSize {
				end := at + v.nt.indexSize
				if !bytes.Equal(prev[at:end], next[at:end]) {
					blocks++
				}
			}
			if len(next) > 0 && blocks != 1 {
				t.Fatalf("key %d changed %d index blocks", j, blocks)
			}
			prev = next
		}
	}
}

func TestNTFSRejectKeyMismatch(t *testing.T) {
	v := mount(t, fixture(t, "NTFS"), "NTFS")
	key := func(ch byte) []byte {
		b := make([]byte, 68)
		put64(b, 5)
		b[64], b[65], b[66] = 1, 1, ch
		return b
	}
	u := ntUpdate{ref: 38, key: key('b')}
	put64(u.key[48:], 1234)
	if v.ntRefresh(&u, 37, key('a'), 2) != fs.OK || v.ntRefresh(&u, 38, key('b'), 1) != fs.OK || !u.found {
		t.Fatal("missing update")
	}
	if v.ntRefresh(&u, 38, key('c'), 2) != fs.Corrupt {
		t.Fatal("duplicate reference accepted")
	}
	for _, ch := range []byte{'a', 'b'} {
		if v.ntRefresh(&u, 39, key(ch), 2) != fs.Corrupt {
			t.Fatal("out of order key accepted")
		}
	}
	for _, field := range []int{0, 65, 66} {
		k := key('b')
		k[field]++
		before := bytes.Clone(k)
		u.found, u.n = false, 0
		if v.ntRefresh(&u, 38, k, 2) != fs.Corrupt || !bytes.Equal(k, before) {
			t.Fatal("changed or accepted mismatched key field", field)
		}
	}
}
