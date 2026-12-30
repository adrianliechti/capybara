package media

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Shorten only the initialized prefix of an existing file. Leave its size,
// allocation and physical contents unchanged, as on a preallocated stream.
func shortenValidData(t *testing.T, v *Volume, path []byte, valid uint64) {
	t.Helper()
	f, r := v.lookup(path)
	if r != fs.OK {
		t.Fatal(r)
	}
	switch v.System() {
	case "exFAT":
		f.ex.valid = valid
		v.exUpdate(f, testTime)
	case "NTFS":
		var m ntFile
		if r := v.ntGet(f.id, &m); r != fs.OK {
			t.Fatal(r)
		}
		a := m.attr(ntData)
		if a == nil || a[8] != 1 {
			t.Fatal("expected nonresident stream")
		}
		put64(a[56:], valid)
		r = v.ntStore(f.id, &m)
	}
	if r := v.finish(r); r != fs.OK {
		t.Fatal(r)
	}
}

// Leave nonzero bytes beyond the initialized prefix, including in its
// last sector. An overwrite must preserve the valid neighbors and never
// expose the stale bytes in the gap or tail.
func TestValidDataLength(t *testing.T) {
	const valid = pageSize - 31
	path := []byte("partial")
	for _, kind := range []string{"exFAT", "NTFS"} {
		for _, edit := range []struct {
			name string
			off  int
			fail bool
		}{
			{"before", valid - 61, false},
			{"across", valid - 3, false},
			{"after", pageSize + sector - 3, false},
			{"failed", pageSize + sector - 3, true},
		} {
			t.Run(kind+"/"+edit.name, func(t *testing.T) {
				d := fixture(t, kind)
				v := mount(t, d, kind)
				want := bytes.Repeat([]byte{0xa5}, 2*pageSize+17)
				for i := range valid {
					want[i] = byte(i*37 + 1)
				}
				if n, r := v.HostIO(fs.HostCreate, path, 0, want, testTime); r != fs.OK || n != len(want) {
					t.Fatal("create", n, r)
				}
				shortenValidData(t, v, path, valid)
				clear(want[valid:])
				check := func(v *Volume) {
					t.Helper()
					got := bytes.Repeat([]byte{0xcc}, len(want)+1)
					n, r := v.HostIO(fs.HostRead, path, 0, got, 0)
					if r != fs.OK || n != len(want) {
						t.Fatalf("read %d of %d bytes: %v", n, len(want), r)
					}
					for i, b := range want {
						if got[i] != b {
							t.Fatalf("byte %d: got %#x, want %#x", i, got[i], b)
						}
					}
				}
				check(mount(t, d, kind))
				v = mount(t, d, kind)
				if edit.fail {
					// The data reached the drive but its flush failed.
					// The new valid length must still be unpublished.
					d.failFlush = d.flushes + 2
				}
				patch := []byte("partial write")
				n, r := v.HostIO(fs.HostWrite, path, uint64(edit.off), patch, testTime)
				if edit.fail {
					if r != fs.IOError || n != 0 || !v.ReadOnly() || !v.Damaged() {
						t.Fatal("failed write", n, r)
					}
				} else {
					if r != fs.OK || n != len(patch) {
						t.Fatal("write", n, r)
					}
					copy(want[edit.off:], patch)
				}
				check(v)
				v = mount(t, d, kind)
				if v.ReadOnly() != edit.fail {
					t.Fatalf("read-only after remount: %t", v.ReadOnly())
				}
				check(v)
			})
		}
	}
}
