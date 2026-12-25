package media

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

func TestAPFS(t *testing.T) {
	d := fixture(t, "APFS")
	if path := os.Getenv("MEDIA_APFS"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		d = &image{data: b}
	}
	v := mount(t, d, "APFS")
	if string(v.Label()) != "STICK" || len(v.ID()) != 36 || d.writes != 0 {
		t.Fatalf("id %q label %q writes %d", v.ID(), v.Label(), d.writes)
	}
	total, free, r := v.Space()
	if r != fs.OK || total == 0 || free == 0 || free >= total {
		t.Fatalf("space %d/%d: %v", free, total, r)
	}
	var entries [16]fs.HostEntry
	n, r := v.List(nil, entries[:], nil)
	if r != fs.OK || n < 2 {
		t.Fatalf("list %d: %v", n, r)
	}
	for _, path := range []string{"docs/hello.txt", "File With Spaces.txt"} {
		want := "from the Mac"
		if path[0] == 'F' {
			want = "APFS file"
		}
		if b, r := v.Read([]byte(path)); r != fs.OK || string(b) != want {
			t.Fatalf("%s: %q, %v", path, b, r)
		}
		if v.ap.flags&1 != 0 {
			if b, r := v.Read(bytes.ToUpper([]byte(path))); r != fs.OK || string(b) != want {
				t.Fatal("case-insensitive lookup", r)
			}
		}
	}
	if d.writes != 0 || d.flushes != 0 {
		t.Fatal("reads changed the disk")
	}
}

// The macOS formatter splits the name records across multiple leaves.
// Directory order differs from both filename and inode order. Walking by
// inode while a directory iterator is open must preserve the iterator.
func TestMacNamesAndSparseFile(t *testing.T) {
	for _, kind := range []string{"APFS", "exFAT"} {
		t.Run(kind, func(t *testing.T) {
			path := os.Getenv("MEDIA_MAC_" + strings.ToUpper(kind))
			var d *image
			if path != "" {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				d = &image{data: b}
			} else {
				d = fixture(t, kind+"-wide")
			}
			v := mount(t, d, kind)
			entries := make([]fs.HostEntry, 730)
			n, r := v.List([]byte("many"), entries, nil)
			if r != fs.OK || n < 721 {
				t.Fatalf("list %d: %v", n, r)
			}
			names := map[string]uint64{}
			for _, e := range entries[:n] {
				names[string(trim(e.Name[:]))] = e.Size
			}
			for i := 0; i < 720; i++ {
				name := fmt.Sprintf("f%04d", i)
				if names[name] != 12 {
					t.Fatalf("missing or wrong size for %s", name)
				}
				if i%19 == 0 || i == 719 {
					got, r := v.Read([]byte("many/" + name))
					if r != fs.OK || string(got) != fmt.Sprintf("payload-%04d", i) {
						t.Fatalf("read %s: %q %v", name, got, r)
					}
				}
			}
			const end = (4 << 20) + 3
			want := make([]byte, end+3)
			copy(want, "begin")
			copy(want[end:], "end")
			for _, off := range []int{0, 1, 4094, end / 2, end - 65536, end - 1, end, end + 2, end + 3} {
				data := bytes.Repeat([]byte{0xaa}, 65536)
				n, r := v.HostIO(fs.HostRead, []byte("many/sparse"), uint64(off), data, 0)
				if r != fs.OK || !bytes.Equal(data[:n], want[off:min(off+len(data), len(want))]) {
					t.Fatalf("sparse read at %d: %d %v", off, n, r)
				}
			}
			if d.writes != 0 || d.flushes != 0 || kind == "exFAT" && v.ReadOnly() {
				t.Fatal("unexpected writes or read-only mount")
			}
		})
	}
}

func TestAPFSChecksums(t *testing.T) {
	d := fixture(t, "APFS")
	v := mount(t, d, "APFS")
	root, r := v.apResolve(v.ap.omap, v.ap.root)
	if r != fs.OK {
		t.Fatal(r)
	}
	part := block.Part{Sectors: d.Sectors(), System: "APFS"}
	for _, i := range []uint64{0, v.ap.super, v.ap.omap, root} {
		at := i*v.ap.unit + 300
		d.data[at] ^= 0x10
		var broken Volume
		if r := broken.Mount(d, part, false); r != fs.BadData {
			t.Fatalf("block %d: %v", i, r)
		}
		d.data[at] ^= 0x10
	}
	// A descriptor with an incomplete map cannot supersede the previous
	// checkpoint, even when the NXSB itself is correctly checksummed.
	for _, i := range []uint64{v.ap.space, v.ap.space + 1, v.ap.space + 2, v.ap.checkpoint - 1, v.ap.checkpoint} {
		at := i*v.ap.unit + 300
		d.data[at] ^= 1
		prev := mount(t, d, "APFS")
		if !prev.ReadOnly() || !prev.Damaged() || prev.ap.xid+1 != v.ap.xid {
			t.Fatalf("block %d: did not recover read-only", i)
		}
		if b, r := prev.Read([]byte("docs/hello.txt")); r != fs.OK || string(b) != "from the Mac" {
			t.Fatal("recovered read", r)
		}
		d.data[at] ^= 1
	}
	// Block zero is a hint. A stale primary superblock must not hide a
	// later transaction in the checkpoint ring.
	copy(d.data[:v.ap.unit], d.data[2*v.ap.unit:3*v.ap.unit])
	other := mount(t, d, "APFS")
	if other.ap.xid != v.ap.xid || other.ap.super != v.ap.super {
		t.Fatal("selected stale transaction")
	}
}
