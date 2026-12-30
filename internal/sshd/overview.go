package sshd

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/shell"
	"golang.org/x/crypto/ssh"
)

// Overview is the subset of the machine report shown on the Pi display.
type Overview struct {
	Name, Arch string
	Build      string `json:"host_build"`
	Memory     uint64
	GiB        uint64 `json:"host_memory_gib"`
	MHz        uint64 `json:"host_mhz"`
	Network    struct{ Address uint32 }
}

// Use the indexed palette so terminals without true colour also show
// the charcoal and yellow bands. Every session restores its own screen.
const (
	charcoal = "\x1b[0;38;5;255;48;5;235m"
	yellow   = "\x1b[0;38;5;235;48;5;220m"
	reset    = "\x1b[0m"
)

func (o Overview) draw(w window, compact bool) string {
	cols, rows := min(int(w.Columns), 512), min(int(w.Rows), 256)
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	var b strings.Builder
	b.WriteString("\x1b[?25l\x1b[H")
	left := cols/16 + 1
	label := func(row, col int, text string) {
		if row < 1 || row > rows || col < 1 || col >= cols {
			return
		}
		// Build names come from firmware. Keep terminal control bytes out.
		text = strings.Map(func(r rune) rune {
			if r < 32 || r > 126 {
				return '?'
			}
			return r
		}, text)
		fmt.Fprintf(&b, "\x1b[%d;%dH%s", row, col, text[:min(len(text), cols-col)])
	}
	ip := netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, o.Network.Address))).String()
	const title = "Capybara OS"
	build := "Build " + o.Build
	if compact {
		b.WriteString(reset + "\x1b[2J" + yellow + "\x1b[2K")
		label(1, 2, title)
		right := o.Name + "   /   " + ip
		if cols > len(title)+len(build)+len(right)+12 {
			label(1, 18, build)
		}
		if cols > len(title)+len(right)+5 {
			label(1, cols-len(right), right)
		}
		b.WriteString(reset + "\x1b[2;1H\x1b[?25h")
		return b.String()
	}

	split := rows*9/16 + 1
	top := rows/9 + 1
	gap := 1
	if rows >= 21 {
		gap = 2
	}
	b.WriteString(charcoal + "\x1b[2J\x1b[1m")
	label(top, left, title)
	b.WriteString(charcoal + "\x1b[38;5;220m")
	if cols >= left+len(title)+len(build)+4 {
		label(top, left+len(title)+4, build)
	} else if gap == 2 {
		label(top+1, left, build)
	}
	b.WriteString(charcoal)
	label(top+gap, left, o.Name+"   /   "+o.Arch)
	if o.GiB == 0 {
		o.GiB = (o.Memory + (1 << 30) - 1) >> 30
	}
	spec := fmt.Sprintf("%d GiB memory", o.GiB)
	if o.MHz != 0 {
		spec += fmt.Sprintf("   /   %d MHz", o.MHz)
	}
	label(top+2*gap, left, spec)

	fmt.Fprintf(&b, "%s\x1b[%d;1H\x1b[J", yellow, split)
	if rows >= 14 {
		label(split+gap, left, "Remote access")
	}
	b.WriteString("\x1b[1m")
	label(split+2*gap, left, shell.SSHCommandPrefix+ip)
	b.WriteString(yellow)
	const prompt = "root@capybara:/# "
	const hint = "F2  Recovery    Ctrl-D  Logout"
	row := rows - rows/10
	if cols-2*left > len(prompt)+len(hint)+3 {
		label(row, cols-left-len(hint)+1, hint)
	} else {
		label(rows, left, hint)
		row = min(row, rows-1)
	}
	label(row, left, prompt)
	b.WriteString("\x1b[?25h")
	return b.String()
}

// The SSH transport may split a function key between packets. Preserve
// ordinary keys (including a paste) for the first real Zsh prompt.
func (o Overview) choose(ctx context.Context, out io.Writer, keys *console.Keyboard, w *window, changes <-chan window) (bool, error) {
	draw := func() error {
		_, err := io.WriteString(out, o.draw(*w, false))
		return err
	}
	if err := draw(); err != nil {
		return false, err
	}
	var timeout <-chan time.Time
	for {
		if b := keys.Rest; len(b) != 0 {
			if b[0] == 4 {
				return false, io.EOF
			}
			partial := false
			for _, key := range []string{"\x1bOQ", "\x1b[12~", "\x1b[[B", "\x1d"} {
				if rest, ok := bytes.CutPrefix(b, []byte(key)); ok {
					keys.Rest = rest
					return true, nil
				}
				partial = partial || strings.HasPrefix(key, string(b))
			}
			if !partial {
				if b[0] == '\r' || b[0] == '\n' {
					keys.Rest = b[1:]
				}
				return false, nil
			}
			if timeout == nil {
				timeout = time.After(150 * time.Millisecond)
			}
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timeout:
			return false, nil
		case next := <-changes:
			*w = next
			if err := draw(); err != nil {
				return false, err
			}
		case in, ok := <-keys.Typed:
			if !ok {
				return false, io.EOF
			}
			if in.Err != nil {
				return false, in.Err
			}
			keys.Rest = append(keys.Rest, in.Data...)
		}
	}
}

func (s *Server) overview(ctx context.Context, ch ssh.Channel, w window, changes <-chan window) error {
	keys := console.NewKeyboard(ctx, ch)
	if _, err := io.WriteString(ch, "\x1b[?1049h"); err != nil {
		return err
	}
	defer io.WriteString(ch, reset+"\x1b[?25h\x1b[?1049l")
	for {
		info, err := s.Overview()
		if err != nil {
			return err
		}
		recovery, err := info.choose(ctx, ch, keys, &w, changes)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := io.WriteString(ch, info.draw(w, true)); err != nil {
			return err
		}
		if recovery {
			if err := s.Console.Interact(ctx, keys, ch, true); err != nil {
				return err
			}
			continue
		}
		id, _, err := s.Native(startShell, 0, w.size()<<16|1, nil)
		if err != nil {
			return err
		}
		err = s.Native.relay(ctx, ch, ch.Stderr(), uintptr(id), &w, changes, keys)
		s.Native(closeShell, uintptr(id), 0, nil)
		var status console.ExitStatus
		if err != nil && !errors.As(err, &status) {
			return err
		}
	}
}
