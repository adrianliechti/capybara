package console

import (
	"context"
	"errors"
	"io"
	"strings"
)

// TerminalOutput restores normal newline handling while the input
// terminal is raw. Interactive guests can already produce CRLF, even
// across two reads. Keep redirected streams byte-for-byte unchanged.
func TerminalOutput(out io.Writer) io.Writer {
	return &terminalOutput{out: out}
}

type terminalOutput struct {
	out io.Writer
	cr  bool
	buf []byte
}

func (w *terminalOutput) Write(p []byte) (int, error) {
	w.buf = w.buf[:0]
	for _, ch := range p {
		if ch == '\n' && !w.cr {
			w.buf = append(w.buf, '\r')
		}
		w.buf = append(w.buf, ch)
		w.cr = ch == '\r'
	}
	if n, err := w.out.Write(w.buf); err != nil {
		return 0, err
	} else if n != len(w.buf) {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

// LaunchLine preserves argv when a native shell invokes the same launcher
// parser used on a machine without host tools. No second shell is involved.
func LaunchLine(program string, args []string) (string, error) {
	switch program {
	case "mola":
		if len(args) != 0 {
			return "", errors.New("usage: mola")
		}
		return "start mola", nil
	case "timmy":
	default:
		return "", errors.New("unknown launcher")
	}
	var b strings.Builder
	b.WriteString(program)
	for _, arg := range args {
		b.WriteByte(' ')
		if arg == "" || strings.ContainsAny(arg, " '\"\\") {
			b.WriteByte('\'')
			b.WriteString(strings.ReplaceAll(arg, "'", "'\\''"))
			b.WriteByte('\'')
		} else {
			b.WriteString(arg)
		}
	}
	if !ValidLine(b.String()) {
		return "", errors.New("expected one line of printable ASCII within the command limit")
	}
	return b.String(), nil
}

// Follow reads the output and status of the exact guest the kernel
// started for this invocation. Detached runs never consume stdin.
func (c Remote) Follow(ctx context.Context, pid uint64, line string, in io.Reader, out io.Writer, tty bool) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	keys := NewKeyboard(ctx, loginInput(line, in, tty))
	return c.attach(ctx, Target{PID: pid, Follow: true}, keys, out)
}
