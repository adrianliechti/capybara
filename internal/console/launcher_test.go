package console

import (
	"io"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
)

func TestLaunchLine(t *testing.T) {
	if line, err := LaunchLine("mola", nil); err != nil || line != "start mola" {
		t.Fatal(line, err)
	}
	for _, bad := range [][]string{
		{"start", "test"}, {"mola", "extra"}, {"timmy", "run", "a\nb"},
		{"timmy", "run", "a\x00b"}, {"timmy", strings.Repeat("x", shell.MaxLine)},
	} {
		if _, err := LaunchLine(bad[0], bad[1:]); err == nil {
			t.Fatalf("accepted invalid argument for %q", bad[0])
		}
	}
	want := []string{"sh", "-c", `echo "$1" 'literal' && echo \\done`, "", "two words", "x'y", "a\"b", " * "}
	line, err := LaunchLine("timmy", append([]string{"run", "-it", "box"}, want...))
	if err != nil {
		t.Fatal(err)
	}
	var cfg guest.Config
	if msg := cfg.ParseLaunch([]byte(strings.TrimPrefix(line, "timmy "))); msg != "" {
		t.Fatal(msg)
	}
	if string(cfg.Run) != "box" || !cfg.Interactive || !cfg.TTY || cfg.ArgCount != len(want) {
		t.Fatalf("unexpected arguments %q", line)
	}
	for i, word := range want {
		if string(cfg.Args[i]) != word {
			t.Fatalf("arg %d is %q, want %q", i, cfg.Args[i], word)
		}
	}
}

func TestTerminalOutput(t *testing.T) {
	var out strings.Builder
	w := TerminalOutput(&out)
	for _, part := range []string{"a\nb\r", "\nc\r\nd\n", "\r", "progress\rfinished\n"} {
		if n, err := io.WriteString(w, part); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	if got := out.String(); got != "a\r\nb\r\nc\r\nd\r\n\rprogress\rfinished\r\n" {
		t.Fatalf("terminal output %q", got)
	}
}
