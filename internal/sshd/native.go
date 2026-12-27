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

func (w window) size() uintptr {
	return uintptr(min(w.Rows, 65535))<<16 | uintptr(min(w.Columns, 65535))
}

// Preserve the original one-shot management protocol and binary transfers.
// Users can always select the Go console explicitly with ssh -t HOST console.
func managementCommand(line string) bool {
	word, _, _ := strings.Cut(strings.TrimSpace(line), " ")
	switch word {
	case "disk", "volume", "update", "machine", "guests", "ssh", "keyboard", "password",
		"start", "attach", "kill", "log", "logs", "mola", "timmy", "ps", "mem", "temp", "usb",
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
			return s.Native.relay(ctx, ch, uintptr(id), changes)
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

// Channel input may block after the process has already exited. Reading is
// the only work delegated to a goroutine, so a stale channel cannot issue a
// syscall after close. session closes the channel on return.
func (call ShellControl) relay(ctx context.Context, ch ssh.Channel, pid uintptr, changes <-chan window) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type packet struct {
		data []byte
		err  error
	}
	input := make(chan packet)
	go func() {
		for {
			buf := make([]byte, 16<<10)
			n, err := ch.Read(buf)
			select {
			case input <- packet{buf[:n], err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	var in packet
	out := make([]byte, 32<<10)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case w := <-changes:
			if _, _, err := call(resizeShell, pid, w.size(), nil); err != nil {
				return err
			}
		default:
		}
		progress := false
		if len(in.data) != 0 {
			n, _, err := call(inputShell, pid, 0, in.data)
			if errors.Is(err, syscall.EPIPE) {
				input = nil
				in = packet{}
			} else if err != nil {
				return err
			} else {
				in.data = in.data[n:]
				progress = n > 0
			}
		}
		if len(in.data) == 0 && in.err != nil {
			if !errors.Is(in.err, io.EOF) {
				return in.err
			}
			if _, _, err := call(eofShell, pid, 0, nil); err != nil {
				return err
			}
			input = nil
			in = packet{}
		}
		n, which, err := call(outputShell, pid, 0, out)
		if err != nil {
			return err
		}
		if n > 0 {
			var target io.Writer = ch
			if which == 1 {
				target = ch.Stderr()
			}
			if _, err := target.Write(out[:n]); err != nil {
				return err
			}
			progress = true
		}
		if ^which <= 255 {
			return console.ExitStatus(^which)
		}
		ready := input
		if len(in.data) != 0 {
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
