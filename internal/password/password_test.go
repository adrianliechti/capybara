package password

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestRecord(t *testing.T) {
	const text = "tres süß, 8443"
	a, err := Record(text)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Record(text)
	if a == b || strings.Contains(a, "8443") || !Check(a, text) || !Check(b+"\n", text) {
		t.Fatal(a, b)
	}
	for _, ch := range a {
		if ch < 32 || ch >= 127 {
			t.Fatalf("the shell does not take %q", a)
		}
	}
	for _, bad := range []string{"", "tres süß, 8444", text + " ", strings.Repeat("x", 1<<20)} {
		if Check(a, bad) {
			t.Errorf("accepted %.20q", bad)
		}
	}
	words := strings.Fields(a)
	for _, bad := range []string{"", "error: file not found", strings.Join(words[:3], " "), "md5 1 " + words[2] + " " + words[3],
		words[0] + " 0 " + words[2] + " " + words[3], words[0] + " 9999999999 " + words[2] + " " + words[3], words[0] + " 1 " + words[2] + " ", words[0] + " 1 ! !"} {
		if Check(bad, text) || Check(bad, "") {
			t.Errorf("accepted the record %q", bad)
		}
	}
	for _, bad := range []string{"", "1234567", "\xff2345678", strings.Repeat("x", longest+1)} {
		if _, err := Record(bad); err == nil {
			t.Errorf("a record of %.20q", bad)
		}
	}
}

// kernel answers like the shell.
type kernel struct {
	files map[string]string
	lines []string
	board Keyboard
}

func (k *kernel) run(line string) (string, error) {
	k.lines = append(k.lines, line)
	cmd, rest, _ := strings.Cut(line, " ")
	switch cmd {
	case "cat":
		if text, ok := k.files[rest]; ok {
			return text + "\n", nil
		}
		return "error: file not found\n", nil
	case "write":
		name, text, _ := strings.Cut(rest, " ")
		k.files[name] = text
	case "keyboard":
		k.board.Layout = rest
	case "ssh":
		switch rest {
		case "on":
			k.files["on"] = ""
			return "The management service starts.\n", nil
		case "off":
			delete(k.files, "on")
		}
		if _, ok := k.files["on"]; !ok {
			return "SSH and SFTP are off.\n", nil
		}
		return "ssh root@10.0.2.15\n", nil
	}
	return "", nil
}

func TestAsk(t *testing.T) {
	const good = "correct horse"
	for _, c := range []struct {
		name, typed string
		board       Keyboard
		old         string // the password before
		on          bool   // the service runs
		want        string // the password after
		lines       string // all commands but those that every case has
		says        []string
	}{
		{name: "later", typed: "\r\n", says: []string{"Welcome", "Without a password"}},
		{name: "nobody", typed: "", says: []string{"Welcome"}},
		{name: "left", typed: good + "\x03"},
		{name: "set", typed: good + "\r\n" + good + "\r\n", want: good, lines: "write, ssh on, ssh", says: []string{"The password is set", "ssh root@10.0.2.15"}},
		{name: "corrected", typed: "x\x15correkt\x7f\x7fct\x1b[A horse\n" + good + "\n", want: good, lines: "write, ssh on, ssh"},
		{name: "short", typed: "short\n" + good + "\n" + good + "\n", want: good, lines: "write, ssh on, ssh", says: []string{"8 characters"}},
		{name: "different", typed: good + "\nwrong horse\n" + good + "\n" + good + "\n", want: good, lines: "write, ssh on, ssh", says: []string{"not the same"}},
		{name: "letters with dots", typed: "zürichsee\n" + "zürichseeü\x7f\n", want: "zürichsee", lines: "write, ssh on, ssh"},
		{name: "swiss", board: Keyboard{Ports: true, Found: true}, typed: "9\n4\n" + good + "\n" + good + "\n", want: good, lines: "keyboard ch, write, ssh on, ssh", says: []string{"4  Swiss", "from 1 to 4"}},
		{name: "us", board: Keyboard{Ports: true, Found: true}, typed: "\n\n", lines: "keyboard us"},
		{name: "known", board: Keyboard{Ports: true, Found: true, Layout: "de"}, typed: "\n"},
		{name: "none", board: Keyboard{Ports: true}, typed: good + "\x0c\n", says: []string{"no USB keyboard"}},
		{name: "changed", old: "old password", on: true, typed: good + "\n" + good + "\n", want: good, lines: "write, ssh reload", says: []string{"new password is set"}},
		{name: "changed, off", old: "old password", typed: good + "\n" + good + "\n", want: good, lines: "write, ssh reload"},
		{name: "kept", old: "old password", on: true, typed: "\n", want: "old password"},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := &kernel{files: map[string]string{}, board: c.board}
			if c.old != "" {
				k.files[File], _ = Record(c.old)
			}
			if c.on {
				k.files["on"] = ""
			}
			var out bytes.Buffer
			err := Ask(strings.NewReader(c.typed), &out, Machine{Run: k.run, Keyboard: func() (Keyboard, error) { return k.board, nil }}, c.old == "")
			if err != nil {
				t.Fatal(err)
			}
			if record, ok := k.files[File]; ok != (c.want != "") || ok && !Check(record, c.want) {
				t.Errorf("the record is %q\n%s", record, &out)
			}
			var lines []string
			for _, line := range k.lines[1:] {
				if strings.HasPrefix(line, "write ") {
					line = "write"
				}
				lines = append(lines, line)
			}
			if got := strings.Join(lines, ", "); got != c.lines {
				t.Errorf("ran %q, want %q", got, c.lines)
			}
			for _, want := range c.says {
				if !strings.Contains(out.String(), want) {
					t.Errorf("no %q in\n%s", want, &out)
				}
			}
			if strings.Contains(out.String(), good) || strings.Contains(out.String(), "zürich") {
				t.Errorf("shows the password:\n%s", &out)
			}
		})
	}
}

// A keyboard that comes while somebody types starts the conversation again.
func TestAskKeyboardComes(t *testing.T) {
	k := &kernel{files: map[string]string{}, board: Keyboard{Ports: true}}
	in, typed := io.Pipe()
	var out bytes.Buffer
	done := make(chan error)
	go func() {
		done <- Ask(in, &out, Machine{Run: k.run, Keyboard: func() (Keyboard, error) { return k.board, nil }}, true)
	}()
	io.WriteString(typed, "typed on the wrong")
	k.board.Found = true
	io.WriteString(typed, "\x0c3\rcorrect horse\rcorrect horse\r")
	if err := <-done; err != nil || k.board.Layout != "de" || !Check(k.files[File], "correct horse") {
		t.Fatalf("%v %+v\n%s", err, k, &out)
	}
}
