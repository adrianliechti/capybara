package sshd

import (
	"context"
	"errors"
	"io"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"golang.org/x/crypto/ssh"
)

// ShellControl connects one authenticated SSH channel to the kernel's
// native shell. No host process is launched by the SSH server itself.
// The kernel returns ENOSYS on images that only have the Go console.
type ShellControl func(op, pid, flags uintptr, data []byte) (int, uint64, error)

// See shellControl in kernel/hostshell.go.
const (
	startShell = iota
	inputShell
	outputShell
	eofShell
	resizeShell
	closeShell
)

type window struct{ Columns, Rows, Width, Height uint32 }

// Window is the size of a terminal.
type Window = window

func (w window) size() uintptr {
	return uintptr(min(w.Rows, 65535))<<16 | uintptr(min(w.Columns, 65535))
}

// Preserve the original one-shot management protocol and binary transfers.
// Users can always select the Go console explicitly with ssh -t HOST console.
func managementCommand(line string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch word {
	case "disk", "volume", "update", "machine", "guests", "ssh", "web", "mole", "keyboard", "wifi", "password",
		"start", "attach", "kill", "log", "logs", "ps", "mem", "temp", "usb",
		"net", "ping", "nslookup", "wget", "reboot", "poweroff", "clear", "write", "append":
		return true
	}
	return false
}

func (s *Server) shell(ctx context.Context, ch ssh.Channel, tty bool, w window, changes <-chan window, command *string) error {
	if command != nil {
		if *command == "console" {
			return s.Console.Shell(ctx, ch, ch, tty)
		}
		if managementCommand(*command) {
			return s.Console.Exec(ctx, *command, ch, ch, tty)
		}
	}
	if s.Native != nil {
		flags := w.size() << 16
		if tty {
			flags |= 1
		}
		var line []byte
		if command != nil {
			flags |= 2
			line = []byte(*command)
		}
		id, _, err := s.Native(startShell, 0, flags, line)
		if err == nil {
			defer s.Native(closeShell, uintptr(id), 0, nil)
			return s.Native.relay(ctx, ch, ch.Stderr(), uintptr(id), &w, changes, console.NewKeyboard(ctx, ch))
		}
		if !errors.Is(err, syscall.ENOSYS) {
			return err
		}
	}
	if command == nil {
		return s.Console.Shell(ctx, ch, ch, tty)
	}
	return s.Console.Exec(ctx, *command, ch, ch, tty)
}

// One reader serves each channel. Window changes also apply to the
// next overview when the session returns from an interactive shell.
func (call ShellControl) relay(ctx context.Context, stdout, stderr io.Writer, pid uintptr, size *window, changes <-chan window, keys *console.Keyboard) error {
	input := keys.Typed
	var in console.Packet
	// A first key from the overview belongs to ZLE. Let the terminal
	// switch out of canonical mode before delivering it.
	waitPrompt := len(keys.Rest) != 0
	out := make([]byte, 32<<10)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case w := <-changes:
			*size = w
			if _, _, err := call(resizeShell, pid, w.size(), nil); err != nil {
				return err
			}
		default:
		}
		progress := false
		if len(in.Data) != 0 {
			n, _, err := call(inputShell, pid, 0, in.Data)
			if errors.Is(err, syscall.EPIPE) {
				input = nil
				in = console.Packet{}
			} else if err != nil {
				return err
			} else {
				in.Data = in.Data[n:]
				progress = n > 0
			}
		}
		if len(in.Data) == 0 && in.Err != nil {
			if !errors.Is(in.Err, io.EOF) {
				return in.Err
			}
			if _, _, err := call(eofShell, pid, 0, nil); err != nil {
				return err
			}
			input = nil
			in = console.Packet{}
		}
		n, which, err := call(outputShell, pid, 0, out)
		if err != nil {
			return err
		}
		if n > 0 {
			var target = stdout
			if which == 1 {
				target = stderr
			}
			if _, err := target.Write(out[:n]); err != nil {
				return err
			}
			progress = true
		}
		if ^which <= 255 {
			return console.ExitStatus(^which)
		}
		if waitPrompt && n > 0 {
			in.Data, keys.Rest, waitPrompt = keys.Rest, nil, false
			continue
		}
		ready := input
		if waitPrompt || len(in.Data) != 0 {
			ready = nil
		}
		if progress {
			select {
			case in = <-ready:
			default:
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case in = <-ready:
		case <-tick.C:
		}
	}
}

// Terminal runs a line, or an interactive shell without one, for a client
// other than SSH. It returns ENOSYS on images that only have the Go console.
func (call ShellControl) Terminal(ctx context.Context, line string, w Window, changes <-chan Window, in io.Reader, out io.Writer) error {
	flags := w.size()<<16 | 1
	var command []byte
	if line != "" {
		flags |= 2
		command = []byte(line)
	}
	id, _, err := call(startShell, 0, flags, command)
	if err != nil {
		return err
	}
	defer call(closeShell, uintptr(id), 0, nil)
	return call.relay(ctx, out, out, uintptr(id), &w, changes, console.NewKeyboard(ctx, in))
}
