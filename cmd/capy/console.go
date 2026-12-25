package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/shell"
)

const (
	keyEnd    = 4  // Ctrl-D leaves the shell
	keyDetach = 20 // Ctrl-T leaves a guest
)

// keyboard hands input to the console that is open at the time. What one
// console did not use is for the next.
type keyboard struct {
	typed chan []byte // closed at the end
	rest  []byte
}

func newKeyboard(in io.Reader) *keyboard {
	k := &keyboard{typed: make(chan []byte)}
	go func() {
		defer close(k.typed)
		for {
			b := make([]byte, 1024)
			n, err := in.Read(b)
			if n > 0 {
				k.typed <- b[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	return k
}

// next returns io.EOF at the end, or the reason why ctx ended.
func (k *keyboard) next(ctx context.Context) ([]byte, error) {
	if b := k.rest; len(b) > 0 {
		k.rest = nil
		return b, nil
	}
	select {
	case b, ok := <-k.typed:
		if !ok {
			return nil, io.EOF
		}
		return b, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

var errRunEnded = errors.New("container exited")

// guestConsole returns nil when the user leaves. An id tells guests of one
// name apart.
func (c *client) guestConsole(name string, id int, follow bool, keys *keyboard, out io.Writer) error {
	path := "/v1/guests/" + url.PathEscape(name) + "/console?"
	if id != 0 {
		path += "id=" + strconv.Itoa(id) + "&"
	}
	if follow {
		path += "follow=1&"
	}
	// Have the connection before both directions want it.
	if _, err := c.text("GET", "/v1/guests", ""); err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	shown := make(chan bool)
	go func() {
		defer close(shown)
		cancel(c.show(ctx, path, out))
	}()
	// Nothing of this guest appears after the return.
	defer func() {
		cancel(nil)
		<-shown
	}()
	for {
		b, err := keys.next(ctx)
		if err == io.EOF {
			if follow {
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
			if _, err := c.textContext(ctx, "POST", path, string(text)); err != nil {
				if ctx.Err() != nil {
					err = context.Cause(ctx)
				}
				return err
			}
		}
		if leave {
			keys.rest = rest
			return nil
		}
	}
}

func (c *client) show(ctx context.Context, path string, out io.Writer) error {
	for next := "0"; ; {
		req, err := http.NewRequestWithContext(ctx, "GET", c.base+path+"from="+next, nil)
		if err != nil {
			return err
		}
		resp, err := c.send(req)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		next = resp.Header.Get("Next")
		if next == "end" {
			return errRunEnded
		}
	}
}

// shell is Capybara's command line. The editing happens here, with the same
// code as on the machine, and Capybara gets whole lines.
func (c *client) shell(keys *keyboard, out io.Writer, echo bool) error {
	if _, err := c.text("GET", "/v1/guests", ""); err != nil {
		return err
	}
	say := func(text string) {
		if echo { // the terminal is raw
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}
		io.WriteString(out, text)
	}
	var end error // of the session, io.EOF if the user wants it
	run := func(line string) {
		err := c.command(line, keys, out, say)
		if no := (refused{}); errors.As(err, &no) {
			say(no.Error() + "\n")
			err = nil
		}
		end = err
	}
	editor := shell.Shell{Put: func(ch byte) { say(string(rune(ch))) }}
	editor.Exec = func(line []byte) shell.Action {
		run(string(line))
		editor.SetDirectory([]byte(c.cwd))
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
		b, err := keys.next(context.Background())
		if err == io.EOF {
			if len(line) > 0 {
				run(string(line))
			}
			if end == io.EOF {
				end = nil
			}
			return end
		}
		ch := b[0]
		keys.rest = b[1:] // a guest that this byte opens may use it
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
func (c *client) command(line string, keys *keyboard, out io.Writer, say func(string)) error {
	args := strings.Fields(line)
	if len(args) == 0 {
		return nil
	}
	switch op := args[0]; {
	case op == "exit" && len(args) == 1:
		return io.EOF
	case op == "attach" && len(args) == 2:
		return c.attach(args[1], keys, out, say)
	case op == "timmy" || op == "mola" && len(args) == 1:
		if op == "mola" {
			line = "start mola"
		}
		text, err := c.post(line)
		if err != nil {
			return err
		}
		say(text)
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
				err := c.guestConsole(name, id, true, keys, out)
				if errors.Is(err, errRunEnded) {
					say("\n")
					return nil
				}
				if err == nil {
					say(fmt.Sprintf("\nDetached from process %d.\n", id))
				}
				return err
			}
		}
		return c.attach(strconv.Itoa(id), keys, out, say)
	}
	text, err := c.post(line)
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

func (c *client) post(line string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	path := "/v1/command"
	if c.cwd != "" && c.cwd != shell.Home {
		path += "?cwd=" + url.QueryEscape(c.cwd)
	}
	return c.textContext(ctx, "POST", path, line)
}

func (c *client) attach(id string, keys *keyboard, out io.Writer, say func(string)) error {
	list, err := c.list()
	if err != nil {
		return err
	}
	for _, g := range list {
		if g.ID == 0 || strconv.Itoa(g.ID) != id {
			continue
		}
		say("Ctrl-T returns to this shell.\n")
		if err := c.guestConsole(g.Name, g.ID, false, keys, out); err != nil {
			say("\n")
			return err
		}
		say("\nDetached from process " + id + ".\n")
		return nil
	}
	say("no such process, try ps\n")
	return nil
}

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// terminal opens the console of a guest, or the shell without a name.
func (c *client) terminal(name []string) error {
	state, err := stty("-g")
	raw := err == nil
	if raw {
		if _, err := stty("raw", "-echo"); err != nil {
			return err
		}
		defer stty(state)
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			<-stop
			stty(state)
			os.Exit(1)
		}()
	}
	keys := newKeyboard(os.Stdin)
	if len(name) == 0 {
		err = c.shell(keys, os.Stdout, raw)
	} else {
		err = c.guestConsole(name[0], 0, false, keys, os.Stdout)
	}
	if raw {
		fmt.Print("\r\n")
	}
	return err
}
