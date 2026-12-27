// Package console handles interactive SSH sessions, remote commands and guest consoles.
package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/shell"
)

type Target struct {
	Name   string
	ID     int    // slot shown in ps
	PID    uint64 // identity of an attached process, even if its slot is reused
	Follow bool   // drain a temporary guest's saved output after it exits
}

// Remote is the transport of a terminal. Directory and input belong to
// each invocation, even when several clients share one connection.
type Remote struct {
	Run     func(ctx context.Context, line, dir string) (text, cwd string, err error)
	Resolve func(id string) (Target, error)
	Show    func(context.Context, Target, io.Writer) error
	Send    func(context.Context, Target, []byte) error
	Recover func(error) bool
}

const (
	keyEnd    = 4  // Ctrl-D leaves the shell
	keyDetach = 20 // Ctrl-T leaves a guest
)

// Keyboard uses one reader for the lifetime of an SSH channel. A new
// shell can take over without a previous reader stealing its first key.
type Keyboard struct {
	Typed <-chan Packet
	Rest  []byte
}

type Packet struct {
	Data []byte
	Err  error
}

func NewKeyboard(ctx context.Context, in io.Reader) *Keyboard {
	typed := make(chan Packet)
	go func() {
		defer close(typed)
		for {
			b := make([]byte, 16<<10)
			n, err := in.Read(b)
			if n > 0 {
				select {
				case typed <- Packet{Data: b[:n]}:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				select {
				case typed <- Packet{Err: err}:
				case <-ctx.Done():
				}
				return
			}
		}
	}()
	return &Keyboard{Typed: typed}
}

func (k *Keyboard) next(ctx context.Context) ([]byte, error) {
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if b := k.Rest; len(b) > 0 {
		k.Rest = nil
		return b, nil
	}
	select {
	case p, ok := <-k.Typed:
		if !ok {
			return nil, io.EOF
		}
		return p.Data, p.Err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// ErrCommand means the command already printed its own diagnostic.
var ErrCommand = errors.New("command failed")

// ExitStatus carries a foreground process result, including success.
type ExitStatus uint8

func (e ExitStatus) Error() string { return fmt.Sprintf("process exited with status %d", e) }

func (c Remote) attach(ctx context.Context, target Target, keys *Keyboard, out io.Writer) error {
	ctx, cancel := context.WithCancelCause(ctx)
	shown := make(chan bool)
	go func() {
		defer close(shown)
		cancel(c.Show(ctx, target, out))
	}()
	// Nothing of this guest appears after the return.
	defer func() {
		cancel(nil)
		<-shown
	}()
	for {
		b, err := keys.next(ctx)
		if err == io.EOF {
			if target.Follow {
				// Piped foreground commands may take time to pull an image.
				<-ctx.Done()
				return context.Cause(ctx)
			}
			select { // the answer to the last line
			case <-time.After(time.Second):
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		if err != nil {
			return err
		}
		text, rest, leave := bytes.Cut(b, []byte{keyDetach})
		if len(text) > 0 {
			if err := c.Send(ctx, target, text); err != nil {
				if ctx.Err() != nil {
					err = context.Cause(ctx)
				}
				return err
			}
		}
		if leave {
			keys.Rest = rest
			return nil
		}
	}
}

// ValidLine is the common limit for an SSH exec request, including transfers.
func ValidLine(line string) bool {
	return len(line) <= shell.MaxLine && strings.IndexFunc(line, func(r rune) bool { return r < 32 || r >= 127 }) < 0
}

// Exec runs one command, including a foreground Timmy run and its stdin.
func (c Remote) Exec(ctx context.Context, line string, in io.Reader, out io.Writer, tty bool) error {
	if !ValidLine(line) {
		return errors.New("expected one line of printable ASCII")
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	s := session{Remote: c, ctx: ctx, keys: NewKeyboard(ctx, loginInput(line, in, tty)), out: out, tty: tty, cwd: shell.Home}
	if err := s.command(line); err != io.EOF {
		return err
	}
	return nil
}

func loginInput(line string, in io.Reader, tty bool) io.Reader {
	// The guest console is a terminal. End a piped password line even
	// when the caller used printf without a final newline.
	args := strings.Fields(line)
	if !tty && len(args) >= 2 && args[0] == "timmy" {
		if args[1] == "login" || len(args) > 2 && (args[1] == "compose" || args[1] == "registry") && args[2] == "login" {
			// Either the password alone or both username and password
			// may be piped. An absent second line cancels an empty login.
			in = io.MultiReader(in, strings.NewReader("\n\n"))
		}
	}
	return in
}

type session struct {
	Remote
	ctx  context.Context
	keys *Keyboard
	out  io.Writer
	tty  bool
	cwd  string
}

func (s *session) say(text string) {
	if s.tty {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	io.WriteString(s.out, text)
}

func (s *session) post(line string) (string, error) {
	text, dir, err := s.Run(s.ctx, line, s.cwd)
	if dir != "" {
		s.cwd = dir
	}
	return text, err
}

func (c Remote) Shell(ctx context.Context, in io.Reader, out io.Writer, echo bool) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	return c.Interact(ctx, NewKeyboard(ctx, in), out, echo)
}

// Interact shares input with the SSH overview across recovery sessions.
func (c Remote) Interact(ctx context.Context, keys *Keyboard, out io.Writer, echo bool) error {
	s := session{Remote: c, ctx: ctx, keys: keys, out: out, tty: echo, cwd: shell.Home}
	say := s.say
	var end error // of the session, io.EOF if the user wants it
	run := func(line string) {
		err := s.command(line)
		var status ExitStatus
		if errors.As(err, &status) {
			say(status.Error() + "\n")
			err = nil
		}
		if errors.Is(err, ErrCommand) {
			err = nil
		}
		if err != nil && c.Recover != nil && c.Recover(err) {
			say(err.Error() + "\n")
			err = nil
		}
		end = err
	}
	editor := shell.Shell{Put: func(ch byte) { say(string(rune(ch))) }}
	editor.Exec = func(line []byte) shell.Action {
		run(string(line))
		editor.SetDirectory([]byte(s.cwd))
		if end != nil {
			return shell.Attached // no prompt
		}
		return shell.Continue
	}
	if echo {
		editor.Prompt()
	}
	var line []byte
	for {
		b, err := keys.next(ctx)
		if err == io.EOF {
			if len(line) > 0 {
				run(string(line))
			}
			if end == io.EOF {
				end = nil
			}
			return end
		}
		if err != nil {
			return err
		}
		ch := b[0]
		keys.Rest = b[1:] // a guest that this byte opens may use it
		switch {
		case echo && ch == keyEnd:
			return nil
		case echo:
			editor.Feed(ch)
		case ch == '\n' || ch == '\r':
			text := string(line)
			if line = line[:0]; text != "" {
				run(text)
			}
		default:
			if len(line) >= shell.MaxLine {
				return errors.New("line too long")
			}
			line = append(line, ch)
		}
		if end == io.EOF {
			return nil
		}
		if end != nil {
			return end
		}
	}
}

// command runs one line. It returns io.EOF if the session is over.
func (s *session) command(line string) error {
	say := s.say
	args := strings.Fields(line)
	if len(args) == 0 {
		return nil
	}
	switch op := args[0]; {
	case op == "exit" && len(args) == 1:
		return io.EOF
	case op == "attach" && len(args) == 2:
		return s.connect(args[1])
	case op == "timmy" || op == "mola" && len(args) == 1:
		if op == "mola" {
			line = "start mola"
		}
		text, err := s.post(line)
		say(text)
		if err != nil {
			return err
		}
		var id int
		if _, err := fmt.Sscanf(text, "Started process %d", &id); err != nil {
			return nil // it says why
		}
		if op == "timmy" {
			// A run includes its name in the reply. It may have finished
			// before another request for the guest list could find it.
			_, tail, ok := strings.Cut(text, " (")
			name, closed := strings.CutSuffix(tail, ").\n")
			if ok && closed {
				say("Ctrl-T returns to this shell.\n")
				err := s.attach(s.ctx, Target{Name: name, ID: id, Follow: true}, s.keys, s.out)
				var status ExitStatus
				if errors.As(err, &status) {
					say("\n")
					if status != 0 {
						return status
					}
					return nil
				}
				if err == nil {
					say(fmt.Sprintf("\nDetached from process %d.\n", id))
				}
				return err
			}
		}
		return s.connect(strconv.Itoa(id))
	}
	text, err := s.post(line)
	say(text)
	if err == nil && len(args) == 1 {
		switch args[0] {
		case "help":
			say("  exit                leave this console, also with Ctrl-D\n")
		case "reboot", "poweroff":
			say("Connection closed.\n")
			return io.EOF
		}
	}
	return err
}

func (s *session) connect(id string) error {
	target, err := s.Resolve(id)
	if err != nil {
		return err
	}
	if target.ID == 0 {
		s.say("no such process, try ps\n")
		return ErrCommand
	}
	s.say("Ctrl-T returns to this shell.\n")
	if err := s.attach(s.ctx, target, s.keys, s.out); err != nil {
		s.say("\n")
		return err
	}
	s.say(fmt.Sprintf("\nDetached from process %d.\n", target.ID))
	return nil
}
