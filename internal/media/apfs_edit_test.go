package media

import (
	"bytes"
	"fmt"
	"os"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Wrap the descriptor, checkpoint-data and internal-pool bitmap rings.
// The two native images start with both trees at level zero and level
// one, respectively. An optional output directory lets fsck_apfs check
// the resulting containers independently of this reader.
func TestAPFSEdit(t *testing.T) {
	for _, kind := range []string{"APFS", "APFS-wide"} {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			if path := os.Getenv("MEDIA_APFS_EDIT"); path != "" {
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				d = &image{data: b}
			}
			v := mount(t, d, "APFS")
			if v.ReadOnly() || d.writes != 0 {
				t.Fatal("expected writable clean image and no mount writes")
			}
			xid := v.ap.xid
			do := func(op uint64, p string, at uint64, b []byte) {
				t.Helper()
				n, r := v.HostIO(op, []byte(p), at, b, testTime+xid)
				xid++
				if r != fs.OK || n != len(b) && op != fs.HostAttrs || v.ap.xid != xid {
					t.Fatalf("xid %d op %d %s: %d %v (checkpoint %d)", xid, op, p, n, r, v.ap.xid)
				}
			}
			rename := func(src, dst string) {
				t.Helper()
				if r := v.Rename([]byte(src), []byte(dst), true, testTime+xid); r != fs.OK {
					t.Fatal(src, dst, r)
				}
				xid++
			}
			read := func(file string, want []byte) {
				t.Helper()
				b := make([]byte, len(want)+1)
				if n, r := v.HostIO(fs.HostRead, []byte(file), 0, b, 0); r != fs.OK || n != len(want) || !bytes.Equal(b[:n], want) {
					t.Fatalf("read %s got %d/%d (%v)", file, n, len(want), r)
				}
			}
			do(fs.HostMkdir, "new", 0, nil)
			do(fs.HostMkdir, "new/sub", 0, nil)
			do(fs.HostAppend, "docs/hello.txt", 0, []byte(" and Capybara"))
			do(fs.HostCreate, "new/sub/empty", 0, nil)
			do(fs.HostPut, "new/swap", 0, []byte("old"))
			rename("new/sub/empty", "new/swap")
			read("new/swap", nil)
			do(fs.HostUnlink, "new/swap", 0, nil)
			rename("new/sub", "docs/moved")
			do(fs.HostRmdir, "docs/moved", 0, nil)
			path := "new/stream"
			do(fs.HostCreate, path, 0, nil)
			var data []byte
			for i := range 100 {
				piece := bytes.Repeat([]byte{byte(i), byte(i * 7), 0}, 5471)
				do(fs.HostAppend, path, 0, piece)
				data = append(data, piece...)
				if i%19 == 0 {
					v = mount(t, d, "APFS")
					if v.ReadOnly() || v.ap.xid != xid {
						t.Fatal("lost checkpoint", i, v.ap.xid, xid)
					}
					read(path, data)
				}
			}
			do(fs.HostWrite, path, 4093, []byte("changed"))
			copy(data[4093:], "changed")
			do(fs.HostResize, path, 950006, nil)
			data = data[:950006:950006]
			do(fs.HostWrite, path, 1000999, []byte("!"))
			data = append(data, make([]byte, 1001000-len(data))...)
			data[len(data)-1] = '!'
			var when [8]byte
			put64(when[:], testTime)
			do(fs.HostAttrs, path, 0600, when[:])
			read(path, data)
			for i := range 45 {
				file := fmt.Sprintf("new/file-%02d", i)
				do(fs.HostCreate, file, 0, []byte(file))
				if i%3 == 0 {
					do(fs.HostUnlink, file, 0, nil)
				}
			}
			do(fs.HostPut, "new/empty", 0, nil)
			saveAPFSImage(t, kind, d, data)
			v = mount(t, d, "APFS")
			if v.ReadOnly() || v.ap.xid != xid {
				t.Fatalf("checkpoint %d want %d (ro %v)", v.ap.xid, xid, v.ReadOnly())
			}
			var stat fs.HostEntry
			if r := v.Stat([]byte(path), &stat); r != fs.OK || stat.Modified != testTime || stat.Mode&0777 != 0600 {
				t.Fatal("attributes", r, stat)
			}
			read(path, data)
			read("docs/hello.txt", []byte("from the Mac and Capybara"))
			read("File With Spaces.txt", []byte("APFS file"))
			if kind == "APFS-wide" {
				for i := range 720 {
					read(fmt.Sprintf("many/f%04d", i), []byte(fmt.Sprintf("payload-%04d", i)))
				}
			}
			t.Logf("checkpoint %d, %d blocks written", xid, d.writes)
		})
	}
}

// A large unlink must release the old file even if no user edits follow.
// Interrupt every sector of the unlink and both cleanup checkpoints.
func TestAPFSRelease(t *testing.T) {
	img := fixture(t, "APFS")
	v := mount(t, img, "APFS")
	path := []byte("big")
	chunk := bytes.Repeat([]byte{0x5a}, 128<<10)
	before := v.ap.free
	base := v.ap.edit.vol
	for i := range 16 {
		op := uint64(fs.HostAppend)
		if i == 0 {
			op = fs.HostCreate
		}
		if n, r := v.HostIO(op, path, 0, chunk, testTime); n != len(chunk) || r != fs.OK {
			t.Fatalf("chunk %d got %d, %v", i, n, r)
		}
	}
	if _, r := v.HostIO(fs.HostWrite, path, 1, chunk[:1], testTime); r != fs.OK {
		t.Fatal("replace", r)
	}
	start := v.ap.xid
	d := &powerCut{image: img, before: map[uint64][sector]byte{}, cut: 1 << 30}
	part := block.Part{System: "APFS", Sectors: d.Sectors()}
	remount := func(dev block.Device) {
		t.Helper()
		*v = Volume{}
		if r := v.Mount(dev, part, false); r != fs.OK || v.ReadOnly() {
			t.Fatalf("cut %d, remount %v (read-only %v)", d.cut, r, v.ReadOnly())
		}
	}
	remove := func() fs.Result {
		remount(d)
		_, r := v.HostIO(fs.HostUnlink, path, 0, nil, testTime)
		return r
	}
	if r := remove(); r != fs.OK {
		t.Fatal("unlink", r)
	}
	steps := d.steps
	remount(img)
	if v.ap.free < before || v.ap.xid != start+3 {
		t.Fatalf("free %d wanted at least %d, xid %d wanted %d", v.ap.free, before, v.ap.xid, start+3)
	}
	for _, off := range []int{224, 232} {
		if got := u64(v.ap.edit.vol[off:]) - u64(base[off:]); got != 513 {
			t.Fatalf("file block counter at %d increased by %d", off, got)
		}
	}
	saveAPFSImage(t, "APFS-freed", img, nil)
	d.restore()
	for _, tear := range []int{0, 137, sector - 2} {
		for cut := 1; cut <= steps; cut++ {
			d.cut, d.tear = cut, tear
			if r := remove(); r != fs.IOError || !v.ReadOnly() || !v.Damaged() {
				t.Fatalf("cut %d/%d at %d got %v (read-only %v)", cut, steps, tear, r, v.ReadOnly())
			}
			remount(img)
			f, r := v.lookup(path)
			if v.ap.xid == start {
				if r != fs.OK || f.size != 2<<20 {
					t.Fatalf("cut %d old file %v size %d", cut, r, f.size)
				}
				check := [3]byte{}
				if n, r := v.HostIO(fs.HostRead, path, 0, check[:], 0); r != fs.OK || n != len(check) || !bytes.Equal(check[:], chunk[:3]) {
					t.Fatal("old data", cut, r)
				}
			} else if r != fs.NotFound || v.ap.xid < start || v.ap.xid > start+3 {
				t.Fatalf("cut %d xid %d lookup %v", cut, v.ap.xid, r)
			}
			d.restore()
		}
	}
	t.Logf("checked %d power cuts", steps*3)
}

// Replacing an existing file across directories updates both directories,
// the moved inode and the deleted file's allocations in one checkpoint.
// Save representative interruptions for independent recovery on macOS.
func TestAPFSRenameRecovery(t *testing.T) {
	img := fixture(t, "APFS")
	base := mount(t, img, "APFS")
	from, to := []byte("docs/hello.txt"), []byte("File With Spaces.txt")
	src, r := base.lookup(from)
	if r != fs.OK {
		t.Fatal(r)
	}
	dst, r := base.lookup(to)
	if r != fs.OK {
		t.Fatal(r)
	}
	d := &powerCut{image: img, before: map[uint64][sector]byte{}, cut: 1 << 30}
	v := new(Volume)
	rename := func() fs.Result {
		*v = *base
		v.disk = d
		return v.Rename(from, to, true, testTime)
	}
	if r := rename(); r != fs.OK || v.ap.xid != base.ap.xid+1 || d.steps != len(d.before)+2 {
		t.Fatal("initial replacement", r, d.steps)
	}
	steps := d.steps
	// The last write publishes a full descriptor, between two flushes.
	publish := steps - pageSize/sector
	descriptor := img.data[v.ap.checkpoint*pageSize:][:pageSize]
	d.restore()
	for _, tear := range []int{0, 137, sector - 1} {
		for cut := 1; cut <= steps; cut++ {
			d.cut, d.tear = cut, tear
			if r := rename(); r != fs.IOError || !v.Damaged() || !v.ReadOnly() {
				t.Fatalf("cut %d/%d at byte %d returned %v", cut, steps, tear, r)
			}
			*v = Volume{}
			if r := v.Mount(img, base.Part(), false); r != fs.OK || v.ReadOnly() {
				t.Fatal("failed to recover a complete checkpoint", cut, tear, r)
			}
			check := func(name []byte, id uint64, data string) {
				t.Helper()
				f, r := v.lookup(name)
				if r != fs.OK || f.id != id {
					t.Fatalf("cut %d byte %d: %q inode %d, want %d (%v)", cut, tear, name, f.id, id, r)
				}
				if b, r := v.Read(name); r != fs.OK || string(b) != data {
					t.Fatalf("cut %d byte %d: %q data %q (%v)", cut, tear, name, b, r)
				}
			}
			published := u64(descriptor) == apCheck(descriptor) && u64(descriptor[16:]) == base.ap.xid+1
			if published {
				if cut < publish || v.ap.xid != base.ap.xid+1 {
					t.Fatal("lost published replacement", cut, tear)
				}
				if _, r := v.lookup(from); r != fs.NotFound {
					t.Fatal("source survived replacement", cut, tear, r)
				}
				check(to, src.id, "from the Mac")
			} else {
				if cut == steps || v.ap.xid != base.ap.xid {
					t.Fatal("lost original checkpoint", cut, tear)
				}
				check(from, src.id, "from the Mac")
				check(to, dst.id, "APFS file")
			}
			if tear == 137 {
				switch cut {
				case publish - 1:
					saveAPFSImage(t, "APFS-unpublished", img, nil)
				case publish:
					saveAPFSImage(t, "APFS-torn", img, nil)
				case steps:
					saveAPFSImage(t, "APFS-published", img, nil)
				}
			}
			d.restore()
		}
	}
	t.Logf("checked %d interruptions of a cross-directory replacement", steps*3)

	// A fresh mount must be able to retry after a torn publication.
	d.cut, d.tear = publish, 137
	if r := rename(); r != fs.IOError || u64(descriptor) == apCheck(descriptor) {
		t.Fatal("expected a torn descriptor", r)
	}
	v = mount(t, img, "APFS")
	if r := v.Rename(from, to, true, testTime); r != fs.OK {
		t.Fatal("retry", r)
	}
	v = mount(t, img, "APFS")
	if b, r := v.Read(to); r != fs.OK || string(b) != "from the Mac" || v.ReadOnly() || v.ap.xid != base.ap.xid+1 {
		t.Fatal("retry lost the replacement", r)
	}
	saveAPFSImage(t, "APFS-retried", img, nil)
}
