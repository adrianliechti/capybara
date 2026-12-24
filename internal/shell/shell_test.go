package shell

import (
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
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
	if strings.Count(out.String(), "capybara> ") != 1 {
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
	exec("roomette\n", "unavailable", Continue)
	s.Machine = func(cmd, arg []byte) Action {
		out.WriteString("<" + string(cmd) + "|" + string(arg) + ">")
		return Attached
	}
	exec("roomette\n", "<roomette|>", Attached)
	exec("attach 2\n", "<attach|2>", Attached)
	exec("nvme format\n", "<nvme|format>", Attached)
	exec("kill\n", "usage:", Continue)
	exec("ps 1\n", "usage:", Continue)
	exec("poweroff\r", "poweroff", PowerOff)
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
		{"wget https://example.com/?a=b   hello ", "wget|https://example.com/?a=b|hello"},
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
	for _, cmd := range []string{"net", "ping", "nslookup", "wget", "roomette", "debian", "reboot", "poweroff"} {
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
	if strings.Contains(help, "wget") || strings.Contains(help, "roomette") {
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
	if got := out.String(); got != "capybara> ping gateway\nping/gatewaycapybara> " {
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
		if string(line) == "roomette" {
			return Attached
		}
		return Continue
	}}
	for _, c := range []byte("lx\bs\r\n\x1b[A\nrm all\x15\nroomette\n") {
		s.Feed(c)
	}
	if ran.String() != "ls|ls|roomette|" || !strings.HasSuffix(out.String(), "capybara> roomette\n") {
		t.Fatalf("%q, %q", ran.String(), out.String())
	}
}
