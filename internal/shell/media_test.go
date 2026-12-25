package shell

import (
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/media"
	"github.com/adrianliechti/capybara/internal/media/testdata"
)

func TestExternalPaths(t *testing.T) {
	disk := memory(mediaimage.Read(t, "exfat"))
	m := new(media.Volume)
	if r := m.Mount(disk, block.Part{System: "exFAT", Sectors: disk.Sectors()}, false); r != fs.OK || m.ReadOnly() {
		t.Fatal("mount", r)
	}
	id := guest.ByUUID + string(m.ID())
	alias := "/mnt/" + id
	var out strings.Builder
	online := true
	s := Shell{Put: func(c byte) { out.WriteByte(c) }, FS: new(fs.Volume), Media: func(path []byte) (*media.Volume, []byte) {
		key, p := guest.SplitMount(path)
		if online && (string(key) == "STICK" || string(key) == id) {
			return m, p
		}
		return nil, nil
	}}
	long := strings.Repeat("Zürich ", 10) + "🐾"
	check := func(cmd, want string) {
		t.Helper()
		out.Reset()
		s.Run([]byte(cmd))
		if got := out.String(); got != want {
			t.Fatalf("%s => %q, want %q", cmd, got, want)
		}
	}
	check("cd /mnt/STICK", "")
	check("mkdir 'a b'", "")
	check("cd \"a b\"", "")
	check("write '"+long+"'   hello  there ", "")
	check("append \""+long+"\" !", "")
	check("cat '"+long+"'", "  hello  there !\n")
	check("ls", "16  "+long+"\n")
	check("mv '"+long+"' '"+alias+"/with spaces'", "")
	check("cat '../with spaces'", "  hello  there !\n")
	check("mv . '../new name'", "")
	check("pwd", "/mnt/STICK/new name\n")
	check("rm '"+alias+"/new name'", "error: current directory, use cd first\n")
	check("write 'unterminated hello", "error: invalid filename\n")
	check("write \"x\"trailing text", "error: invalid filename\n")
	check("write '' text", "error: invalid filename\n")
	check("write 'bad\xff' contents", "error: invalid filename\n")
	check("touch 'new file'", "")
	check("rm 'new file'", "")
	check("ls", "(empty)\n")
	check("mv '../with spaces' /local", "error: it is on another disk\n")
	// Even with a native disk at /mnt/STICK, loss of the external
	// selector cannot redirect a relative write to that hidden path.
	native := make(memory, fs.Sectors*512)
	if r := fs.Format(native); r != fs.OK {
		t.Fatal(r)
	}
	if r := s.FS.Mount(native, make([]byte, fs.Memory)); r != fs.OK {
		t.Fatal(r)
	}
	for _, name := range []string{"mnt", "mnt/STICK"} {
		if r := s.FS.MakeDirectory([]byte(name)); r != fs.OK {
			t.Fatal(r)
		}
	}
	check("cd ..", "")
	online = false
	check("write lost must-fail", "error: no filesystem mounted\n")
	check("ls "+alias, "error: no filesystem mounted\n")
	if _, r := s.FS.Stat([]byte("mnt/STICK/lost")); r != fs.NotFound {
		t.Fatal("write fell through to native disk", r)
	}
	online = true
	check("cat 'with spaces'", "  hello  there !\n")
}
