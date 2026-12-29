package password

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/adrianliechti/capybara/internal/shell"
)

// Machine is what the conversation needs from the kernel.
type Machine struct {
	Run      func(line string) (string, error) // of the shell
	Keyboard func() (Keyboard, error)
	Wifi     func() (Wireless, error)
}

// Keyboard is the one at the machine itself, which may also have a serial port.
type Keyboard struct {
	Ports  bool   `json:"ports"` // there are USB ports for one
	Found  bool   `json:"found"`
	Layout string `json:"layout"` // empty until somebody has chosen one
}

// Layouts are those of internal/usb, in the order of the question.
var Layouts = []struct{ Name, Title string }{{"us", "US"}, {"uk", "UK"}, {"de", "German"}, {"ch", "Swiss"}}

const (
	askLayout   = "Its number, or Enter for US: "
	askPassword = "New password, or Enter to do this later: "
	askNew      = "New password, or Enter to keep the old one: "
	askAgain    = "The same once more: "

	keyboardNews = 12 // Ctrl-L, which the kernel types when a keyboard comes or goes
)

var (
	errLater = errors.New("later")
	errNews  = errors.New("another keyboard")
)

type talk struct {
	in   *bufio.Reader
	out  io.Writer
	m    Machine
	told bool // that there is no keyboard

	first, offered bool // Wi-Fi

	ask string
	cr  bool
}

// Ask sets the password of the machine. At the first start it also says hello.
// Who does not want to choose one now can leave with Enter.
func Ask(in io.Reader, out io.Writer, m Machine, first bool) error {
	t := &talk{in: bufio.NewReader(in), out: out, m: m, ask: askNew, first: first}
	old, err := m.Run("cat " + File)
	if err != nil {
		return err
	}
	fresh := strings.HasPrefix(old, "error: ")
	if fresh {
		t.ask = askPassword
	}
	if first {
		t.say("Welcome to Capybara OS. This machine has no password yet. Choose one, and you\ncan use SSH and SFTP from another computer.\n")
	}
	for {
		text, err := t.choose()
		if err == errNews {
			continue
		}
		if err == errLater {
			if t.say("\n"); fresh {
				t.say("Without a password, only this console manages the machine. Type password to\nchoose one.\n")
			}
			return nil
		}
		if err != nil {
			return err
		}
		return t.keep(text, fresh)
	}
}

func (t *talk) say(format string, args ...any) { fmt.Fprintf(t.out, format, args...) }

// choose returns a password that somebody typed twice.
func (t *talk) choose() (string, error) {
	if err := t.keyboard(); err != nil {
		return "", err
	}
	if t.first && !t.offered {
		t.offered = true
		if err := t.offer(); err == errNews {
			return "", err
		} else if err != nil {
			t.say("Wi-Fi setup failed (%v). Try wifi join later.\n\n", err)
		}
	}
	for {
		text, err := t.line(t.ask, true)
		if err != nil {
			return "", err
		}
		if text == "" {
			return "", errLater
		}
		if err := Valid(text); err != nil {
			t.say("That does not work: %v.\n", err)
			continue
		}
		again, err := t.line(askAgain, true)
		if err != nil {
			return "", err
		}
		if again == text {
			return text, nil
		}
		t.say("These two are not the same. Try again.\n")
	}
}

// keyboard asks what is on the keys. With the wrong layout, somebody would set
// another password than they think, and see it only at the login.
func (t *talk) keyboard() error {
	k, err := t.m.Keyboard()
	if err != nil {
		return err
	}
	if !k.Found {
		if k.Ports && !t.told {
			t.told = true
			t.say("There is no USB keyboard. You can connect one now.\n")
		}
		return nil
	}
	if k.Layout != "" {
		return nil
	}
	t.say("\nWhich keyboard is this?\n")
	for i, l := range Layouts {
		t.say("  %d  %s\n", i+1, l.Title)
	}
	for {
		text, err := t.line(askLayout, false)
		if err != nil {
			return err
		}
		if text = strings.TrimSpace(text); text == "" {
			text = "1"
		}
		if len(text) == 1 && text[0] >= '1' && int(text[0]-'1') < len(Layouts) {
			out, err := t.m.Run("keyboard " + Layouts[text[0]-'1'].Name)
			t.say("%s\n", out)
			return err
		}
		t.say("Type a number from 1 to %d.\n", len(Layouts))
	}
}

// line reads one line. What is secret shows only that the keys arrive.
func (t *talk) line(prompt string, secret bool) (string, error) {
	t.say("%s", prompt)
	var text []byte
	erase := func() {
		_, n := utf8.DecodeLastRune(text)
		if text = text[:len(text)-n]; n > 0 {
			t.say("\b \b")
		}
	}
	escape := 0 // a key that sends several characters
	for {
		ch, err := t.in.ReadByte()
		if err != nil {
			return "", errLater
		}
		after := t.cr
		t.cr = ch == '\r'
		switch {
		case ch == '\n' && after:
		case ch == '\r' || ch == '\n':
			t.say("\n")
			return string(text), nil
		case ch == 3 || ch == 4 || ch == 20: // Ctrl-C, Ctrl-D and Ctrl-T
			return "", errLater
		case ch == keyboardNews:
			return "", errNews
		case ch == 27:
			escape = 1
		case escape == 1 && (ch == '[' || ch == 'O'):
			escape = 2
		case escape == 2:
			if ch >= 0x40 && ch <= 0x7e {
				escape = 0
			}
		case ch == 21: // Ctrl-U
			for len(text) > 0 {
				erase()
			}
		case ch == 8 || ch == 127:
			erase()
		case ch >= 32 && len(text) < 2*longest:
			escape = 0
			if text = append(text, ch); !secret {
				t.out.Write(text[len(text)-1:])
			} else if utf8.RuneStart(ch) {
				t.say("*")
			}
		}
	}
}

// keep stores the password and has the service use it.
func (t *talk) keep(text string, fresh bool) error {
	record, err := Record(text)
	if err != nil {
		return err
	}
	if out, err := t.m.Run("write " + File + " " + record); err != nil {
		return err
	} else if out != "" {
		return errors.New(strings.TrimPrefix(strings.TrimSpace(out), "error: "))
	}
	if !fresh {
		// Drop sessions authenticated with the old password. The kernel
		// keeps the existing SSH setting, even if the disk is now full.
		if _, err := t.m.Run("ssh reload"); err != nil {
			return err
		}
		t.say("The new password is set.\n")
		return nil
	}
	t.say("The password is set. The command password changes it.\n\n")
	out, err := t.m.Run("ssh on")
	for end := time.Now().Add(20 * time.Second); err == nil && !strings.Contains(out, shell.SSHCommandPrefix); {
		if time.Now().After(end) {
			break // without a cable, for example
		}
		time.Sleep(200 * time.Millisecond)
		out, err = t.m.Run("ssh")
	}
	t.say("%s", out)
	return err
}
