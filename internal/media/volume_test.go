package media

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

type image struct {
	data                                  []byte
	ro                                    bool
	writes, flushes, failWrite, failFlush int
}

func (d *image) Sectors() uint64 { return uint64(len(d.data) / sector) }
func (d *image) ReadOnly() bool  { return d.ro }
func (d *image) Read(at uint64, b []byte) bool {
	return block.Valid(d.Sectors(), at, len(b)) && copy(b, d.data[at*sector:]) == len(b)
}
func (d *image) Write(at uint64, b []byte) bool {
	d.writes++
	return d.writes != d.failWrite && !d.ro && block.Valid(d.Sectors(), at, len(b)) && copy(d.data[at*sector:], b) == len(b)
}
func (d *image) Flush() bool { d.flushes++; return d.flushes != d.failFlush && !d.ro }

func TestVolumeBudget(t *testing.T) {
	// The kernel runtime only uses word transfers when both ends align.
	var v Volume
	if size := unsafe.Sizeof(v); size > 2<<20 {
		t.Fatalf("media mount occupies %d bytes", size)
	}
	for name, offset := range map[string]uintptr{
		"transfer":     unsafe.Offsetof(v.buffer),
		"bulk":         unsafe.Offsetof(v.bulk),
		"marker":       unsafe.Offsetof(v.marker),
		"zeros":        unsafe.Offsetof(v.zeros),
		"page":         unsafe.Offsetof(v.pages) + unsafe.Offsetof(v.pages[0].data),
		"stride":       unsafe.Sizeof(v.pages[0]),
		"master":       unsafe.Offsetof(v.nt) + unsafe.Offsetof(v.nt.master),
		"APFS catalog": unsafe.Offsetof(v.ap) + unsafe.Offsetof(v.ap.page),
	} {
		if offset%8 != 0 {
			t.Fatalf("%s buffer unaligned at %d", name, offset)
		}
	}
}

// Use the same images for every driver. The optional mkfs tests also
// leave their results for the independent filesystem checkers.
func TestImages(t *testing.T) {
	dir := os.Getenv("MEDIA_IMAGES")
	if dir == "" {
		t.Skip("run make test-media")
	}
	for _, kind := range []string{"exFAT", "ext4", "NTFS"} {
		t.Run(kind, func(t *testing.T) {
			in := filepath.Join(dir, strings.ToLower(kind))
			b, err := os.ReadFile(in + ".img")
			if err != nil {
				t.Fatal(err)
			}
			d := &image{data: b}
			if kind != "exFAT" {
				v := mount(t, d, kind)
				name := []byte("incoming")
				if contents, r := v.Read(name); r != fs.NotFound {
					if r != fs.OK || string(contents) != "native input" {
						t.Fatalf("reading native file: %q %v", contents, r)
					}
					if _, r := v.HostIO(fs.HostAppend, name, 0, []byte(" modified"), testTime); r != fs.OK {
						t.Fatal("appending to native file", r)
					}
				}
			}
			exercise(t, &image{data: b}, kind)
			if err := os.WriteFile(in+".out", b, 0600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIndexedDirectory(t *testing.T) {
	dir := os.Getenv("MEDIA_IMAGES")
	var d *image
	if dir != "" {
		b, err := os.ReadFile(filepath.Join(dir, "indexed.img"))
		if err != nil {
			t.Fatal(err)
		}
		d = &image{data: b}
	} else {
		d = fixture(t, "ext4-indexed")
	}
	v := mount(t, d, "ext4")
	before, r := v.lookup([]byte("many"))
	var inode extInode
	if r != fs.OK || v.extGet(before.id, &inode, false) != fs.OK || inode.flags()&extIndex == 0 || !v.ext.csum {
		t.Fatal("expected a checksummed indexed directory")
	}
	list := make([]fs.HostEntry, 750)
	if n, r := v.List([]byte("many"), list, nil); n != len(list) || r != fs.OK {
		t.Fatalf("got %d of %d entries (%v)", n, len(list), r)
	}
	name := []byte("many/key-749")
	if got, r := v.Read(name); r != fs.OK || string(got) != "749" {
		t.Fatal("bad indexed lookup", r)
	}
	if _, r := v.HostIO(fs.HostPut, name, 0, []byte("changed"), testTime); r != fs.OK {
		t.Fatal("editing existing file in indexed directory", r)
	}
	for i := range 140 {
		name := fmt.Sprintf("many/Grüezi-%03d-%s", i, strings.Repeat("q", 50))
		if _, r := v.HostIO(fs.HostCreate, []byte(name), 0, []byte(name), testTime); r != fs.OK {
			t.Fatalf("insert %d: %v", i, r)
		}
		if i%17 == 0 {
			v = mount(t, d, "ext4")
		}
	}
	if r := v.Rename([]byte("many/key-1"), []byte("many/renamed"), false, testTime); r != fs.OK {
		t.Fatal("rename", r)
	}
	if _, r := v.HostIO(fs.HostUnlink, []byte("many/key-2"), 0, nil, testTime); r != fs.OK {
		t.Fatal("unlink", r)
	}
	v = mount(t, d, "ext4")
	after, r := v.lookup([]byte("many"))
	if r != fs.OK || after.size <= before.size || v.extGet(after.id, &inode, false) != fs.OK || inode.flags()&extIndex == 0 {
		t.Fatal("missing index or no leaf split", r)
	}
	if n, r := v.List([]byte("many"), make([]fs.HostEntry, 889), nil); r != fs.OK || n != 889 {
		t.Fatal("listing after edits", n, r)
	}
	for _, i := range []int{0, 37, 98, 139} {
		path := fmt.Sprintf("many/Grüezi-%03d-%s", i, strings.Repeat("q", 50))
		if b, r := v.Read([]byte(path)); r != fs.OK || string(b) != path {
			t.Fatal("missing name after leaf split", path, r)
		}
	}
	if dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "indexed.out"), d.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func mount(t testing.TB, d *image, kind string) *Volume {
	t.Helper()
	v := new(Volume)
	if r := v.Mount(d, block.Part{Sectors: d.Sectors(), System: kind}, false); r != fs.OK {
		t.Fatalf("mount %s: %v", kind, r)
	}
	return v
}

func exercise(t *testing.T, d *image, kind string) {
	t.Helper()
	v := mount(t, d, kind)
	if d.writes != 0 || v.ReadOnly() || len(v.ID()) == 0 || string(v.Label()) != "STICK" {
		t.Fatalf("%s id=%q label=%q readonly=%v writes=%d", kind, v.ID(), v.Label(), v.ReadOnly(), d.writes)
	}
	total, free, r := v.Space()
	if r != fs.OK || total < free || free == 0 {
		t.Fatalf("space %d %d: %s", total, free, r)
	}
	now := uint64(time.Date(2025, 6, 17, 10, 52, 13, 0, time.UTC).UnixNano())
	do := func(op uint64, name string, off uint64, b []byte, want fs.Result) {
		t.Helper()
		if n, r := v.HostIO(op, []byte(name), off, b, now); r != want || r == fs.OK && n != len(b) && op != fs.HostAttrs {
			t.Fatalf("%s op %d %s @%d got %d %s, want %s", kind, op, name, off, n, r, want)
		}
	}
	move := func(from, to string, replace bool, want fs.Result) {
		t.Helper()
		if r := v.Rename([]byte(from), []byte(to), replace, now); r != want {
			t.Fatalf("rename %s to %s: %s, want %s", from, to, r, want)
		}
	}
	check := func(name string, expected []byte) {
		t.Helper()
		var entry fs.HostEntry
		if r := v.Stat([]byte(name), &entry); r != fs.OK || entry.Size != uint64(len(expected)) {
			t.Fatalf("stat %s: %s, size %d want %d", name, r, entry.Size, len(expected))
		}
		dst := make([]byte, len(expected)+1)
		if n, r := v.HostIO(fs.HostRead, []byte(name), 0, dst, 0); r != fs.OK || n != len(expected) || !bytes.Equal(dst[:n], expected) {
			t.Fatalf("read %s: %s, got %d of %d", name, r, n, len(expected))
		}
	}
	do(fs.HostMkdir, "docs", 0, nil, fs.OK)
	do(fs.HostMkdir, "docs", 0, nil, fs.Exists)
	do(fs.HostMkdir, "docs/more", 0, nil, fs.OK)
	do(fs.HostRmdir, "docs", 0, nil, fs.NotEmpty)
	move("docs", "docs/more/no", false, fs.TooDeep)
	name := "docs/more/Grüezi world 🦫.txt"
	do(fs.HostCreate, name, 0, []byte("hello"), fs.OK)
	do(fs.HostCreate, name, 0, nil, fs.Exists)
	do(fs.HostAppend, name, 0, []byte("!"), fs.OK)
	check(name, []byte("hello!"))
	if kind != "ext4" {
		check("Docs/MORE/grÜezi world 🦫.txt", []byte("hello!"))
	}
	large := bytes.Repeat([]byte("0123456"), 16000)
	do(fs.HostWrite, name, 6, large, fs.OK)
	v = mount(t, d, kind)
	check(name, append([]byte("hello!"), large...))
	do(fs.HostWrite, name, 4093, []byte("across blocks"), fs.OK)
	data := append([]byte("hello!"), large...)
	copy(data[4093:], "across blocks")
	check(name, data)
	do(fs.HostResize, name, 3, nil, fs.OK)
	do(fs.HostWrite, name, 9073, []byte("x"), fs.OK)
	expected := make([]byte, 9074)
	copy(expected, "hel")
	expected[9073] = 'x'
	check(name, expected)
	move(name, "hello.txt", false, fs.OK)
	check("hello.txt", expected)
	do(fs.HostPut, "docs/result", 0, []byte("ready"), fs.OK)
	move("docs/result", "hello.txt", false, fs.Exists)
	move("docs/result", "hello.txt", true, fs.OK)
	do(fs.HostRmdir, "docs/more", 0, nil, fs.OK)
	do(fs.HostRmdir, "docs", 0, nil, fs.OK)
	do(fs.HostPut, "sample", 0, large, fs.OK)
	do(fs.HostUnlink, "sample", 0, nil, fs.OK)
	v = mount(t, d, kind)
	check("hello.txt", []byte("ready"))
	when := uint64(time.Date(2044, 2, 29, 23, 59, 47, 120000000, time.UTC).UnixNano())
	var modified [8]byte
	put64(modified[:], when)
	do(fs.HostAttrs, "hello.txt", 0644, modified[:], fs.OK)
	v = mount(t, d, kind)
	var entry fs.HostEntry
	if r := v.Stat([]byte("hello.txt"), &entry); r != fs.OK || entry.Modified != when {
		t.Fatalf("modified %d, want %d (%v)", entry.Modified, when, r)
	}
	var list [10]fs.HostEntry
	n, r := v.List(nil, list[:], nil)
	if r != fs.OK || n == 0 {
		t.Fatalf("list: %s count %d", r, n)
	}
	t.Logf("%s: %d root entries, %d writes, %d flushes", kind, n, d.writes, d.flushes)
	d.ro = true
	v = mount(t, d, kind)
	check("hello.txt", []byte("ready"))
	writes := d.writes
	do(fs.HostPut, "hello.txt", 0, []byte("forbidden"), fs.ReadOnly)
	move("hello.txt", "changed", false, fs.ReadOnly)
	if d.writes != writes {
		t.Fatal("tried writing on a read-only drive")
	}
}

// Native fallocate leaves allocated blocks whose old contents must remain
// invisible. Force a split at both ends, more than four runs, and regrowth.
func TestExt4Preallocation(t *testing.T) {
	d := fixture(t, "ext4")
	dir := os.Getenv("MEDIA_IMAGES")
	name := []byte("prealloc")
	if dir != "" {
		b, err := os.ReadFile(filepath.Join(dir, "prealloc.img"))
		if err != nil {
			t.Fatal(err)
		}
		d = &image{data: b}
	} else {
		// Give the same ordinary contiguous allocation the on-disk
		// unwritten flag as debugfs fallocate in the independent test.
		v := mount(t, d, "ext4")
		if _, r := v.HostIO(fs.HostPut, name, 0, make([]byte, 96*v.ext.unit), testTime); r != fs.OK {
			t.Fatal(r)
		}
		f, r := v.lookup(name)
		var e extInode
		if r != fs.OK || v.extGet(f.id, &e, false) != fs.OK || u16(e.raw[42:]) != 1 {
			t.Fatal("contiguous fixture required")
		}
		e.raw[57] |= 0x80
		e.checksum(&v.ext)
		copy(d.data[e.addr:], e.raw[:v.ext.inodeSize])
	}
	v := mount(t, d, "ext4")
	f, r := v.lookup(name)
	var e extInode
	if r != fs.OK || v.extGet(f.id, &e, false) != fs.OK || v.extLoadTree(&e) != fs.OK {
		t.Fatal("missing preallocation", r)
	}
	unit := v.ext.unit
	for _, run := range v.ext.tree.runs[:v.ext.tree.n] {
		if !run.unwritten {
			t.Fatal("expected unwritten blocks")
		}
		lo, hi := run.block*unit, (run.block+run.length)*unit
		for i := lo; i < hi; i++ {
			d.data[i] = 0xcc
		}
	}
	want := make([]byte, 96*unit)
	check := func() {
		t.Helper()
		v = mount(t, d, "ext4")
		got := make([]byte, len(want)+1)
		if n, r := v.HostIO(fs.HostRead, name, 0, got, 0); r != fs.OK || n != len(want) || !bytes.Equal(got[:n], want) {
			t.Fatalf("preallocation data: %d %v", n, r)
		}
	}
	check()
	for _, off := range []uint64{unit - 1, 27*unit + 19, 64*unit - 3, 4*unit + 5, 12*unit + 1} {
		if n, r := v.HostIO(fs.HostWrite, name, off, []byte("payload"), testTime); r != fs.OK || n != 7 {
			t.Fatal("write", n, r)
		}
		copy(want[off:], "payload")
		check()
	}
	for _, size := range []uint64{50*unit + 1, 96 * unit} {
		if _, r := v.HostIO(fs.HostResize, name, size, nil, testTime); r != fs.OK {
			t.Fatal("resize", r)
		}
		if size < uint64(len(want)) {
			clear(want[size:])
		}
		want = want[:size]
		check()
	}
	if dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "prealloc.out"), d.data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "prealloc.expected"), want, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCaseRenameAndEmptyReplace(t *testing.T) {
	for _, kind := range []string{"exFAT", "NTFS", "APFS", "ext4"} {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			v := mount(t, d, kind)
			for _, name := range []string{"letter", "other"} {
				if _, r := v.HostIO(fs.HostCreate, []byte(name), 0, nil, testTime); r != fs.OK {
					t.Fatal(r)
				}
			}
			if r := v.Rename([]byte("letter"), []byte("LETTER"), false, testTime); r != fs.OK {
				t.Fatal("change case", r)
			}
			v = mount(t, d, kind)
			var entries [12]fs.HostEntry
			n, r := v.List(nil, entries[:], nil)
			found := false
			for _, e := range entries[:n] {
				if string(trim(e.Name[:])) == "LETTER" {
					found = true
				}
			}
			if r != fs.OK || !found {
				t.Fatal("lost new spelling", r)
			}
			if r := v.Rename([]byte("LETTER"), []byte("other"), true, testTime); r != fs.OK {
				t.Fatal("replace empty", r)
			}
			v = mount(t, d, kind)
			if _, r := v.Read([]byte("LETTER")); r != fs.NotFound {
				t.Fatal("source left behind", r)
			}
			if b, r := v.Read([]byte("other")); r != fs.OK || len(b) != 0 {
				t.Fatal("target missing", r)
			}
		})
	}
}

func TestReadDirWindows(t *testing.T) {
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS"} {
		t.Run(kind, func(t *testing.T) {
			v := mount(t, fixture(t, kind), kind)
			dir := []byte("entries")
			if r := v.Create(dir, true, 0750, testTime); r != fs.OK {
				t.Fatal(r)
			}
			for _, name := range []string{"first", "second", "third", "fourth", "fifth"} {
				if r := v.Create([]byte("entries/"+name), false, 0640, testTime); r != fs.OK {
					t.Fatal(r)
				}
			}
			var all [5]fs.HostEntry
			if n, r := v.List(dir, all[:], nil); n != len(all) || r != fs.OK {
				t.Fatal(n, r)
			}
			var page [2]fs.HostEntry
			var ids [2]uint64
			if _, r := v.List(dir, page[:], nil); r != fs.Full {
				t.Fatal("short unpaged listing succeeded", r)
			}
			if n, r := v.ReadDir(dir, 1, page[:], nil); r != fs.OK || n != len(page) || page[0] != all[1] || page[1] != all[2] {
				t.Fatalf("reading a page without inodes: %d, %v", n, r)
			}
			seen := map[uint64]bool{}
			for at := 0; at <= len(all); {
				n, r := v.ReadDir(dir, uint64(at), page[:], ids[:])
				if n != min(len(all)-at, len(page)) || r != fs.OK {
					t.Fatalf("at %d: %d entries, %v", at, n, r)
				}
				if n == 0 {
					break
				}
				for i, item := range page[:n] {
					path := []byte("entries/" + string(trim(item.Name[:])))
					var st fs.HostEntry
					id, r := v.StatInode(path, &st)
					if r != fs.OK || id == 0 || seen[id] || id != ids[i] || item != all[at+i] || item != st {
						t.Fatalf("inconsistent directory entry %q, id %d, %v", path, id, r)
					}
					seen[id] = true
				}
				at += n
			}
			name := []byte("entries/first")
			var st fs.HostEntry
			first, _ := v.StatInode(name, &st)
			for _, op := range []uint64{fs.HostWrite, fs.HostResize} {
				var data []byte
				if op == fs.HostWrite {
					data = []byte("changed")
				}
				if _, r := v.HostIO(op, name, 0, data, testTime); r != fs.OK {
					t.Fatal(r)
				}
				if id, r := v.StatInode(name, &st); id != first || r != fs.OK {
					t.Fatal("inode changed on write or truncate", id, r)
				}
			}
		})
	}
}
