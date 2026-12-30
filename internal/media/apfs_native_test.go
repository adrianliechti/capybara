package media

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Keep the expected payload separate from the disk for independent
// readback by the Apple driver. Normal Go tests never attach images.
func saveAPFSImage(t *testing.T, name string, d *image, want []byte) {
	t.Helper()
	out := os.Getenv("MEDIA_APFS_OUT")
	if out == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(out, name+".out"), d.data, 0600); err != nil {
		t.Fatal(err)
	}
	if want != nil {
		if err := os.WriteFile(filepath.Join(out, name+".expected"), want, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

// The native check appends to an existing file, moves the long stream
// and creates a reply on macOS. Reopen the ejected image in memory and
// send a second edit back to the Mac.
func TestAPFSMacReturn(t *testing.T) {
	out := os.Getenv("MEDIA_APFS_RETURN")
	if out == "" {
		t.Skip("run sh test/media/check-apfs.sh --native on macOS")
	}
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	d := &image{data: read("APFS-mac.dmg")}
	v := mount(t, d, "APFS")
	if v.ReadOnly() || d.writes != 0 || d.flushes != 0 {
		t.Fatalf("Mac return mount: read-only %v, damaged %v, writes %d, flushes %d", v.ReadOnly(), v.Damaged(), d.writes, d.flushes)
	}
	check := func(name string, want []byte) {
		t.Helper()
		b := make([]byte, len(want)+1)
		n, r := v.HostIO(fs.HostRead, []byte(name), 0, b, 0)
		if r != fs.OK || !bytes.Equal(b[:n], want) {
			t.Fatalf("%s: got %d bytes, want %d (%v)", name, n, len(want), r)
		}
	}
	want := read("APFS.expected")
	check("docs/moved", want)
	check("docs/hello.txt", []byte("from the Mac and Capybara and back"))
	check("new/reply", []byte("Mac"))
	if _, r := v.lookup([]byte("new/stream")); r != fs.NotFound {
		t.Fatal("old name after native rename", r)
	}
	path := []byte("docs/moved")
	var stat fs.HostEntry
	if r := v.Stat(path, &stat); r != fs.OK || stat.Mode&0777 != 0640 {
		t.Fatal("mode after native chmod", r, stat.Mode)
	}
	data := []byte("across pages")
	if n, r := v.HostIO(fs.HostWrite, path, 4094, data, testTime); r != fs.OK || n != len(data) {
		t.Fatal("overwrite", n, r)
	}
	copy(want[4094:], data)
	if r := v.Rename(path, []byte("new/received"), false, testTime); r != fs.OK {
		t.Fatal("return rename", r)
	}
	if _, r := v.HostIO(fs.HostAppend, []byte("new/reply"), 0, []byte(" acknowledged"), testTime); r != fs.OK {
		t.Fatal("append to native file", r)
	}
	v = mount(t, d, "APFS")
	check("new/received", want)
	check("new/reply", []byte("Mac acknowledged"))
	if v.ReadOnly() {
		t.Fatal("return image no longer writable")
	}
	saveAPFSImage(t, "APFS-return", d, want)
}

// Run once per native image so a rejected feature cannot hide another
// feature that the writer would accidentally accept on its own.
func TestAPFSMacReadOnly(t *testing.T) {
	path := os.Getenv("MEDIA_APFS_REJECT")
	if path == "" {
		t.Skip("run sh test/media/check-apfs.sh --native on macOS")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	d := &image{data: data}
	v := mount(t, d, "APFS")
	if !v.ReadOnly() || v.Damaged() {
		t.Fatalf("expected a clean read-only mount of %s", path)
	}
	file := []byte("docs/hello.txt")
	if b, r := v.Read(file); r != fs.OK || string(b) != "from the Mac" {
		t.Fatal("lost read access", r)
	}
	if n, r := v.HostIO(fs.HostAppend, file, 0, []byte("no"), testTime); n != 0 || r != fs.ReadOnly {
		t.Fatal("unexpected append", n, r)
	}
	if r := v.Rename(file, []byte("moved"), false, testTime); r != fs.ReadOnly {
		t.Fatal("unexpected rename", r)
	}
	if d.writes != 0 || d.flushes != 0 {
		t.Fatal("changed unsupported volume")
	}
}
