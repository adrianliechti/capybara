package media

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media/testdata"
)

var writable = []string{"exFAT", "ext4", "NTFS"}

func fixture(t testing.TB, kind string) *image {
	t.Helper()
	return &image{data: mediaimage.Read(t, kind)}
}

func TestPortableFiles(t *testing.T) {
	for _, kind := range writable {
		t.Run(kind, func(t *testing.T) { exercise(t, fixture(t, kind), kind) })
	}
}

const testTime = 1750000000000000000

// Exercise the same positioned I/O API that the kernel offers SFTP. Every
// successful edit is compared with a plain byte slice independent of the
// on-disk representation, including on the native WFS filesystem.
func TestFilesystemModel(t *testing.T) {
	for _, kind := range append([]string{"WFS2", "APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			var d *image
			if kind == "WFS2" {
				d = &image{data: make([]byte, fs.Sectors*sector)}
				if r := fs.Format(d); r != fs.OK {
					t.Fatal(r)
				}
			} else {
				d = fixture(t, kind)
			}
			var op func(uint64, []byte, uint64, []byte, uint64) (int, fs.Result)
			var move func([]byte, []byte) fs.Result
			remount := func() {
				if kind == "WFS2" {
					v := new(fs.Volume)
					if r := v.Mount(d, make([]byte, fs.Memory)); r != fs.OK {
						t.Fatal(r)
					}
					op, move = v.HostIO, v.ReplaceFile
				} else {
					v := mount(t, d, kind)
					if v.ReadOnly() {
						t.Fatal("unexpected read-only remount")
					}
					op = v.HostIO
					move = func(a, b []byte) fs.Result { return v.Rename(a, b, true, testTime) }
				}
			}
			remount()
			const files = 19
			var model [files][]byte
			paths := [files][]byte{}
			for i := range paths {
				paths[i] = []byte(fmt.Sprintf("file-%02d", i))
			}
			check := func(step, i int) {
				t.Helper()
				want := model[i]
				got := make([]byte, len(want)+1)
				n, r := op(fs.HostRead, paths[i], 0, got, 0)
				if want == nil {
					if r != fs.NotFound {
						t.Fatalf("operation %d: removed file %d is %v", step, i, r)
					}
				} else if r != fs.OK || n != len(want) || !bytes.Equal(got[:n], want) {
					t.Fatalf("operation %d: file %d read %d/%d bytes (%v) or contents differ", step, i, n, len(want), r)
				}
			}
			rng := rand.New(rand.NewPCG(1789, 3571))
			edges := [...]int{0, 1, 31, 511, 512, 513, 1023, 1024, 3072, 4095, 4096, 4097, 16383, 16384}
			for step := range 800 {
				i := rng.IntN(files)
				old := model[i]
				data := make([]byte, 1+rng.IntN(3100))
				for j := range data {
					data[j] = byte(rng.Uint32())
				}
				off := edges[rng.IntN(len(edges))]
				action := uint64(fs.HostPut)
				if old != nil {
					switch rng.IntN(8) {
					case 0:
						j := (i + 1 + rng.IntN(files-1)) % files
						if r := move(paths[i], paths[j]); r != fs.OK {
							t.Fatalf("step %d rename %d to %d: %v", step, i, j, r)
						}
						model[j], model[i] = old, nil
						check(step, i)
						check(step, j)
						continue
					case 1:
						action, data = fs.HostUnlink, nil
						model[i] = nil
					case 2:
						action, data = fs.HostResize, nil
						model[i] = make([]byte, off)
						copy(model[i], old)
					case 3, 4, 5, 6:
						action = fs.HostWrite
						if step%3 == 0 {
							off = len(old)
							action = fs.HostAppend
						}
						model[i] = make([]byte, max(len(old), off+len(data)))
						copy(model[i], old)
						copy(model[i][off:], data)
					}
				}
				if action == fs.HostPut {
					off = 0
					model[i] = data
				}
				if n, r := op(action, paths[i], uint64(off), data, testTime); r != fs.OK || n != len(data) {
					t.Fatalf("step %d, file %d op %d @%d: n=%d, %v", step, i, action, off, n, r)
				}
				check(step, i)
				if step%47 == 0 {
					remount()
					for j := range model {
						check(step, j)
					}
				}
			}
			remount()
			for i := range model {
				check(800, i)
			}
		})
	}
}

// Allow a deliberately fragmented file to grow while the directory crosses
// cluster, extent and index node boundaries. Keep the large index on disk
// for an independent checker when running against fresh mkfs images.
func TestDirectoryGrowth(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			out := ""
			if dir := os.Getenv("MEDIA_IMAGES"); dir != "" && kind != "APFS" {
				base := filepath.Join(dir, strings.ToLower(kind))
				b, err := os.ReadFile(base + ".img")
				if err != nil {
					t.Fatal(err)
				}
				d = &image{data: b}
				out = base + ".growth"
			}
			v := mount(t, d, kind)
			put := func(op uint64, path string, b []byte) {
				t.Helper()
				if _, r := v.HostIO(op, []byte(path), 0, b, testTime); r != fs.OK {
					t.Fatalf("%s op %d: %v", path, op, r)
				}
			}
			put(fs.HostMkdir, "many", nil)
			put(fs.HostCreate, "striped", nil)
			var expected []byte
			const count = 180
			name := func(i int) string { return fmt.Sprintf("many/chunk-%03d-%s", i, strings.Repeat("f", i%65)) }
			for i := range count {
				b := bytes.Repeat([]byte{byte(i + 1)}, 4096)
				if i < 48 {
					put(fs.HostAppend, "striped", b)
					expected = append(expected, b...)
				}
				put(fs.HostCreate, name(count-1-i), b)
				if i%23 == 0 {
					v = mount(t, d, kind)
				}
			}
			for i := 0; i < count; i += 3 {
				put(fs.HostUnlink, name(i), nil)
			}
			v = mount(t, d, kind)
			list := make([]fs.HostEntry, count)
			n, r := v.List([]byte("many"), list, nil)
			if r != fs.OK || n != 120 {
				t.Fatalf("directory: %d, %v", n, r)
			}
			seen := map[string]bool{}
			for _, e := range list[:n] {
				p := "many/" + string(bytes.TrimRight(e.Name[:], "\x00"))
				if seen[p] || e.Size != 4096 {
					t.Fatal("bad entry", p)
				}
				seen[p] = true
			}
			for i := range count {
				p := name(i)
				if seen[p] != (i%3 != 0) {
					t.Fatalf("presence of %s", p)
				}
				if !seen[p] {
					continue
				}
				data, r := v.Read([]byte(p))
				if r != fs.OK || !bytes.Equal(data, bytes.Repeat([]byte{byte(count - i)}, 4096)) {
					t.Fatalf("read %s: %v", p, r)
				}
			}
			b := make([]byte, len(expected))
			if n, r := v.HostIO(fs.HostRead, []byte("striped"), 0, b, 0); r != fs.OK || n != len(b) || !bytes.Equal(b, expected) {
				t.Fatalf("fragmented read: %d, %v", n, r)
			}
			if out != "" {
				if err := os.WriteFile(out, d.data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			for i := range count {
				if seen[name(i)] {
					put(fs.HostUnlink, name(i), nil)
				}
			}
			put(fs.HostRmdir, "many", nil)
			put(fs.HostUnlink, "striped", nil)
			v = mount(t, d, kind)
			if v.ReadOnly() {
				t.Fatal("read-only after cleanup")
			}
		})
	}
}

func TestPartitionFences(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			src := fixture(t, kind)
			const pad = 17 * sector
			d := &image{data: bytes.Repeat([]byte{0xab}, len(src.data)+2*pad)}
			copy(d.data[pad:], src.data)
			var v Volume
			if r := v.Mount(d, block.Part{First: 17, Sectors: src.Sectors(), System: kind}, false); r != fs.OK {
				t.Fatal(r)
			}
			if _, r := v.HostIO(fs.HostPut, []byte("bytes"), 0, bytes.Repeat([]byte("!"), 9217), testTime); r != fs.OK {
				t.Fatal(r)
			}
			for _, b := range [][]byte{d.data[:pad], d.data[len(d.data)-pad:]} {
				if !bytes.Equal(b, bytes.Repeat([]byte{0xab}, pad)) {
					t.Fatal("wrote outside partition")
				}
			}
		})
	}
}
