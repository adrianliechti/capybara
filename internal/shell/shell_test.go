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

func TestRemoteControl(t *testing.T) {
	var out strings.Builder
	s := Shell{
		Standalone: true,
		Put:        func(c byte) { out.WriteByte(c) },
		Remote: func(arg []byte) {
			out.WriteByte('/')
			out.Write(arg)
		},
	}
	s.execute([]byte("help"))
	if !strings.Contains(out.String(), "remote [on|off]") || strings.Contains(out.String(), "disconnect") {
		t.Fatal(out.String())
	}
	for _, tc := range []struct{ line, want string }{
		{"remote", "/"},
		{"remote on", "/on"},
		{"remote  off ", "/off"},
		{"remote test", "usage: remote [on|off]\n"},
		{"remote on other", "usage: remote [on|off]\n"},
	} {
		out.Reset()
		if s.execute([]byte(tc.line)) != Continue || out.String() != tc.want {
			t.Fatalf("%q produced %q", tc.line, out.String())
		}
	}

	s.LineMode = true
	feed := func(line string) Action {
		out.Reset()
		var action Action
		for i := range len(line) {
			action = s.Feed(line[i])
		}
		return action
	}
	feed("help\r\n")
	if got := out.String(); strings.Contains(got, "remote [on|off]") || strings.Contains(got, "Up recalls") ||
		!strings.Contains(got, "disconnect") || strings.Count(got, "capybara> ") != 1 {
		t.Fatal(got)
	}
	feed("remote off\n")
	if got := out.String(); got != "unavailable on this console\ncapybara> " {
		t.Fatal(got)
	}
	for _, invalid := range []string{"exit\x00", "exit\x1b[A", "exit\x15exit", "exit" + strings.Repeat(" ", MaxLine)} {
		if feed(invalid+"\n") != Continue || !strings.HasPrefix(out.String(), "error: ") {
			t.Fatalf("invalid line executed: %q", out.String())
		}
	}
	if feed("exit\n") != Disconnect || out.Len() != 0 {
		t.Fatal("line client failed to disconnect")
	}
}
