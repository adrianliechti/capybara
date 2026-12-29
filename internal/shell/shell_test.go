package shell

import (
	"bytes"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
)

func TestTerminal(t *testing.T) {
	var out strings.Builder
	s := Shell{FS: new(fs.Volume), Put: func(c byte) { out.WriteByte(c) }}
	exec := func(input, expected string, action Action) {
		t.Helper()
		out.Reset()
		got := Continue
		for _, ch := range []byte(input) {
			if a := s.Feed(ch); a != Continue {
				got = a
			}
		}
		if got != action || !strings.Contains(out.String(), expected) {
			t.Fatalf("%q => %d %q, want %d containing %q", input, got, out.String(), action, expected)
		}
	}
	exec("help\r\n", "write NAME", Continue)
	if strings.Count(out.String(), "capybara:/> ") != 1 {
		t.Fatal("duplicate CRLF prompt")
	}
	exec("\x1b[A\n", "write NAME", Continue)
	exec("hell\x7fp\n", "write NAME", Continue)
	exec("ls\n", "no filesystem mounted", Continue)
	exec("rm hello world\n", "usage: rm NAME", Continue)
	exec("reboot yes\n", "unexpected argument", Continue)
	exec("reboot"+strings.Repeat(" ", MaxLine)+"\n", "line too long", Continue)
	exec("poweroff\x03", "^C", Continue)
	exec("poweroff\x15reboot\n", "reboot", Reboot)
	exec("mola\n", "unavailable", Continue)
	s.Machine = func(cmd, arg []byte) Action {
		out.WriteString("<" + string(cmd) + "|" + string(arg) + ">")
		return Attached
	}
	exec("mola\n", "<mola|>", Attached)
	exec("attach 2\n", "<attach|2>", Attached)
	exec("disk format nvme\n", "<disk|format nvme>", Attached)
	exec("kill\n", "usage:", Continue)
	exec("ps 1\n", "usage:", Continue)
	exec("poweroff\r", "poweroff", PowerOff)
}

type memory []byte

func (m memory) Sectors() uint64                    { return uint64(len(m) / 512) }
func (m memory) ReadOnly() bool                     { return false }
func (m memory) Read(sector uint64, b []byte) bool  { return copy(b, m[sector*512:]) == len(b) }
func (m memory) Write(sector uint64, b []byte) bool { return copy(m[sector*512:], b) == len(b) }
func (m memory) Flush() bool                        { return true }

// Every command for files knows the names of files on another disk.
func TestSeveralDisks(t *testing.T) {
	var disks [2]fs.Volume
	for i := range disks {
		d := make(memory, fs.Sectors*512)
		if err := fs.Format(d); err != fs.OK {
			t.Fatal(err)
		}
		if err := disks[i].Mount(d, make([]byte, fs.Memory)); err != fs.OK {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	s := Shell{Put: func(c byte) { out.WriteByte(c) }, Find: func(path []byte) (*fs.Volume, []byte) {
		disk, rest := guest.SplitMount(path)
		switch string(disk) {
		case "/":
			return &disks[0], rest
		case "archive":
			return &disks[1], rest
		}
		return nil, nil
	}, Mounts: func(uuid bool) {
		if !uuid {
			out.WriteString("by-uuid/\narchive/\n")
		}
	}}
	for _, c := range [][2]string{
		{"pwd", "/\n"},
		{"write note here", ""},
		{"write wifi.key secret", "error: no filesystem mounted\n"},
		{"cat /wifi.key", "error: no filesystem mounted\n"},
		{"cat /note", "here\n"},
		{"ls /mnt", "by-uuid/\narchive/\n"},
		{"mkdir /mnt", "error: no filesystem mounted\n"},
		{"mkdir /project", ""},
		{"cd /project", ""},
		{"mkdir mnt", ""},
		{"mv mnt /", "error: invalid filename\n"},
		{"rm mnt", ""},
		{"mv . /shop", ""},
		{"pwd", "/shop\n"},
		{"cd ..", ""},
		{"rm shop", ""},
		{"cd /mnt/archive", ""},
		{"pwd", "/mnt/archive\n"},
		{"cat ../.././note", "here\n"},
		{"cd missing", "error: file not found\n"},
		{"pwd", "/mnt/archive\n"},
		{"cd ..", ""},
		{"pwd", "/mnt\n"},
		{"cd ../..", ""},
		{"pwd", "/\n"},
		{"cd", ""},
		{"write usb:note wrong", "error: invalid filename\n"},
		{"write /mnt/archive/note there", ""},
		{"append /mnt/archive/note  too", ""},
		{"cat note", "here\n"},
		{"cat /mnt/archive/note", "there too\n"},
		{"cat /mnt/archive//note", "there too\n"},
		{"mkdir /mnt/archive/dir", ""},
		{"mv /mnt/archive/note /mnt/archive/dir", ""},
		{"touch /mnt/archive/empty", ""},
		{"ls", "dir  mnt/\n4  note\n"},
		{"ls /mnt/archive/", "dir  dir/\n0  empty\n"},
		{"ls /mnt/archive/dir", "9  note\n"},
		{"mkdir /mnt/archive/dir/child", ""},
		{"cd /mnt/archive/dir/child", ""},
		{"mv .. ../../long-haul", ""},
		{"pwd", "/mnt/archive/long-haul/child\n"},
		{"cat ../note", "there too\n"},
		{"mv .. ../../dir", ""},
		{"pwd", "/mnt/archive/dir/child\n"},
		{"mv . ../child2", ""},
		{"pwd", "/mnt/archive/dir/child2\n"},
		{"rm .", "error: current directory, use cd first\n"},
		{"cd", ""},
		{"rm /mnt/archive/dir/child2", ""},
		{"mv note /mnt/archive/", "error: it is on another disk\n"},
		{"mv /mnt/archive/dir/note note", "error: it is on another disk\n"},
		{"mv /mnt/archive/dir/note /mnt/archive/", ""},
		{"rm /mnt/archive/note", ""},
		{"rm /mnt/archive/dir", ""},
		{"ls /mnt/archive//", "0  empty\n"},
		{"df /mnt/archive/ x", "usage: df [DISK]\n"},
		{"ls /mnt/sd/", "error: no filesystem mounted\n"},
		{"cat /mnt/sd/note", "error: no filesystem mounted\n"},
		{"write /mnt/sd/note text", "error: no filesystem mounted\n"},
		{"mv note /mnt/sd/note", "error: no filesystem mounted\n"},
		{"df /mnt/sd/", "error: no filesystem mounted\n"},
	} {
		out.Reset()
		if s.Run([]byte(c[0])); out.String() != c[1] {
			t.Errorf("%s: %q, want %q", c[0], out.String(), c[1])
		}
	}
	for disk, want := range map[string]string{"": "1/", "/mnt/archive/": "1/"} {
		out.Reset()
		if s.Run([]byte("df " + disk)); !strings.Contains(out.String(), "WFS2  "+want) {
			t.Errorf("df %s: %q", disk, out.String())
		}
	}
	out.Reset()
	if s.Run([]byte("help")); !strings.Contains(out.String(), "/mnt/by-uuid/UUID") {
		t.Error("no help about other disks")
	}
}

func TestTextSpacing(t *testing.T) {
	_, args := word([]byte("  write  log   hello  there "))
	name, data := word(args)
	if string(name) != "log" || string(data) != "  hello  there " {
		t.Fatalf("%q %q", name, data)
	}
}

func TestNetworkCommands(t *testing.T) {
	var result strings.Builder
	s := Shell{
		Put: func(c byte) { result.WriteByte(c) },
		Network: func(cmd, arg, file []byte) {
			result.WriteString(string(cmd) + "|" + string(arg) + "|" + string(file))
		},
	}
	for _, tc := range []struct{ line, want string }{
		{"net", "net||"},
		{"ping 10.0.2.2", "ping|10.0.2.2|"},
		{"nslookup  example.com ", "nslookup|example.com|"},
		{"wget https://example.com/?a=b   hello ", "wget|https://example.com/?a=b|/hello"},
		{"wget https://example.com", "wget|https://example.com|"},
		{"net x", "usage:"},
		{"ping", "usage:"},
		{"nslookup a b", "usage:"},
		{"wget a b c", "usage:"},
	} {
		result.Reset()
		if s.execute([]byte(tc.line)) != Continue || !strings.HasPrefix(result.String(), tc.want) {
			t.Errorf("%q produced %q, want %q", tc.line, result.String(), tc.want)
		}
	}
}

func TestStandalone(t *testing.T) {
	var out strings.Builder
	s := Shell{Standalone: true, Put: func(c byte) { out.WriteByte(c) }}
	s.execute([]byte("help"))
	help := out.String()
	if !strings.Contains(help, "write NAME") || !strings.Contains(help, "clear, help") {
		t.Fatal(help)
	}
	for _, cmd := range []string{"net", "ping", "nslookup", "wget", "mola", "timmy", "temp", "reboot", "poweroff"} {
		if strings.Contains(help, cmd) {
			t.Errorf("help lists %s", cmd)
		}
		out.Reset()
		if s.execute([]byte(cmd)) != Continue || !strings.Contains(out.String(), "unavailable") {
			t.Errorf("expected %s to be unavailable", cmd)
		}
	}
}

func TestStandaloneNetworkAndRedraw(t *testing.T) {
	var out strings.Builder
	s := Shell{
		Standalone: true,
		Put:        func(c byte) { out.WriteByte(c) },
		Network: func(cmd, arg, file []byte) {
			out.Write(cmd)
			out.WriteByte('/')
			out.Write(arg)
		},
	}
	s.execute([]byte("help"))
	help := out.String()
	for _, cmd := range []string{"net ", "ping HOST", "nslookup HOST"} {
		if !strings.Contains(help, cmd) {
			t.Fatalf("missing %q in %q", cmd, help)
		}
	}
	if strings.Contains(help, "wget") || strings.Contains(help, "mola") {
		t.Fatal(help)
	}
	for _, c := range []byte("ping gat") {
		s.Feed(c)
	}
	out.Reset()
	s.Redraw()
	for _, c := range []byte("eway\r") {
		s.Feed(c)
	}
	if got := out.String(); got != "capybara:/> ping gateway\nping/gatewaycapybara:/> " {
		t.Fatalf("lost the partial line: %q", got)
	}
	out.Reset()
	s.execute([]byte("wget http://example.test"))
	if out.String() != "unavailable on this board\n" {
		t.Fatal(out.String())
	}
}

// A client edits lines like the machine does, and runs them there.
func TestExec(t *testing.T) {
	var out, ran strings.Builder
	s := Shell{Put: func(c byte) { out.WriteByte(c) }, Exec: func(line []byte) Action {
		ran.Write(line)
		ran.WriteByte('|')
		if string(line) == "mola" {
			return Attached
		}
		return Continue
	}}
	for _, c := range []byte("lx\bs\r\n\x1b[A\nrm all\x15\nmola\n") {
		s.Feed(c)
	}
	if ran.String() != "ls|ls|mola|" || !strings.HasSuffix(out.String(), "capybara:/> mola\n") {
		t.Fatalf("%q, %q", ran.String(), out.String())
	}
}
