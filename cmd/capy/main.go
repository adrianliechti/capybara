// Command capy manages a Capybara machine from another computer, after a login
// with the password of the machine.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/adrianliechti/capybara/internal/console"
)

const usage = `usage: capy login ADDRESS         log in, with the password of the machine
       capy logout                 end this session
       capy guests                 list running and saved guests
       capy disks                  show mount names, UUIDs and USB ports
       capy timmy [ARG...]         run Timmy on the machine, including Compose
       capy start NAME             start the guest of NAME.vm
       capy stop NAME              end a guest at once, like a power loss
       capy console                use Capybara's shell, exit leaves
       capy console NAME           use the console of a guest, Ctrl-T leaves
       capy logs NAME              show its last output
       capy image NAME FILE        store a program that starts guests
       capy import NAME FILE       copy a raw disk to a new volume
       capy export NAME FILE       copy a volume that no guest uses to a new file
       capy api                    show the API address and certificate fingerprint
       capy files [DIR]            list files on a prepared disk
       capy put FILE [REMOTE]      upload a file to /mnt/main or another disk
       capy get REMOTE [FILE]      copy to a new local file or standard output
       capy run COMMAND...         run a command of Capybara's shell, such as
                                   volume create web 8192
                                   write web.vm image=mola disk=web forward=8080:80
       capy update                 show the versions of Capybara itself
       capy update FILE            send a new one, and wait whether it works
       capy update switch          go back to the other one

The command api in Capybara's shell shows its address. Commands go to the machine
of the last login, or to the one whose address is in CAPYBARA.`

type client struct {
	base    string
	session string
	http    *http.Client
}

// refused is what the service says when it does not do something.
type refused struct {
	code int
	text string
}

func (r refused) Error() string { return r.text }

func (c *client) do(method, path string, body io.Reader, size int64) (*http.Response, error) {
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if size > 0 {
		req.ContentLength = size
	}
	return c.send(req)
}

func (c *client) send(req *http.Request) (*http.Response, error) {
	if c.session != "" {
		req.Header.Set("Authorization", "Session "+c.session)
	}
	// Someone may just have plugged in a disk or changed a setting
	// on the physical console, outside the management service.
	if req.Method == "GET" {
		switch req.URL.Path {
		case "/v1/machine", "/v1/guests", "/v1/volumes":
			req.Header.Set("Cache-Control", "no-cache")
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, refused{resp.StatusCode, strings.TrimSpace(string(text))}
	}
	return resp, nil
}

func (c *client) text(method, path, body string) (string, error) {
	return c.textContext(context.Background(), method, path, body)
}

func (c *client) textContext(ctx context.Context, method, path, body string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	resp, err := c.send(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.Header.Get("X-Capybara-Status") == "1" {
		err = console.ErrCommand
	}
	return string(b), err
}

type guest struct {
	Service  bool      `json:"service"`
	Bundled  bool      `json:"bundled"`
	Settings *struct{} `json:"settings"`
	ID       int       `json:"id"` // zero if it does not run
	Name     string    `json:"name"`
	State    string    `json:"state"`
	StartsIn int       `json:"starts_in_s"`
	CPU      uint64    `json:"cpu_ms"`
	Memory   uint64    `json:"memory_bytes"`
	// Address is that of a guest with one of its own.
	Address  string                         `json:"address"`
	Services []struct{ Name, State string } `json:"services"`
}

func (c *client) list() ([]guest, error) {
	text, err := c.text("GET", "/v1/guests", "")
	if err != nil {
		return nil, err
	}
	var list []guest
	err = json.Unmarshal([]byte(text), &list)
	// Older services list idle built-in commands alongside the instances.
	return slices.DeleteFunc(list, func(g guest) bool {
		return g.Service || g.State == "off" && g.Bundled && g.Settings == nil
	}), err
}

func (c *client) guests() error {
	list, err := c.list()
	if err != nil {
		return err
	}
	fmt.Printf("%-20s %10s %12s  %s\n", "NAME", "CPU", "MEMORY", "ADDRESS")
	for _, g := range list {
		line := fmt.Sprintf("%-20s %9.1fs %8d MiB  %s", g.Name, float64(g.CPU)/1000, g.Memory>>20, g.Address)
		switch g.State {
		case "off":
			line = fmt.Sprintf("%-20s %10s", g.Name, "off")
		case "waiting":
			line = fmt.Sprintf("%-20s %10s", g.Name, fmt.Sprintf("in %d s", g.StartsIn))
		}
		fmt.Println(strings.TrimRight(line, " "))
		for _, service := range g.Services {
			fmt.Printf("  %-18s %10s\n", service.Name, service.State)
		}
	}
	return nil
}

// api prints the address and fingerprint of the authenticated server.
func (c *client) api() error {
	resp, err := c.do("GET", "/v1/session", nil, 0)
	if err != nil {
		return err
	}
	resp.Body.Close()
	sum := sha256.Sum256(resp.TLS.PeerCertificates[0].Raw)
	fmt.Printf("%s\nSHA-256 fingerprint of the certificate:\n%s\n", c.base, showPrint(hex.EncodeToString(sum[:])))
	return nil
}

func (c *client) image(name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	resp, err := c.do("PUT", "/v1/images/"+url.PathEscape(name), f, info.Size())
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *client) importVolume(name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	r, w := io.Pipe()
	defer r.Close()
	go func() {
		z, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		_, err := io.CopyN(z, f, info.Size())
		if err == nil {
			err = z.Close()
		}
		w.CloseWithError(err)
	}()
	req, err := http.NewRequest("PUT", c.base+"/v1/volumes/"+url.PathEscape(name), r)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Volume-Size", strconv.FormatInt(info.Size(), 10))
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *client) exportVolume(name, path string) error {
	resp, err := c.do("GET", "/v1/volumes/"+url.PathEscape(name), nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	size, err := strconv.ParseInt(resp.Header.Get("Volume-Size"), 10, 64)
	if err != nil {
		return errors.New("the server does not know volumes")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = expand(f, resp.Body, size)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// expand leaves holes for zeros, and checks the size and the checksum.
func expand(f *os.File, body io.Reader, size int64) error {
	z, err := gzip.NewReader(body)
	if err != nil {
		return err
	}
	b := make([]byte, 256<<10)
	zeros := make([]byte, len(b))
	at := int64(0)
	for {
		n, err := io.ReadFull(z, b)
		if n > 0 && !bytes.Equal(b[:n], zeros[:n]) {
			if _, err := f.WriteAt(b[:n], at); err != nil {
				return err
			}
		}
		at += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF && at == size {
			break
		}
		if err != nil {
			return err
		}
	}
	// ReadFull hides whether the end was a proper one.
	if _, err := z.Read(b); err != io.EOF || at != size {
		return fmt.Errorf("received %d of %d bytes: %v", at, size, err)
	}
	return f.Truncate(size)
}

func run(args []string) error {
	op := ""
	if len(args) > 0 {
		op = args[0]
	}
	valid := op == "timmy" || op == "disks" && len(args) == 1 || op == "files" && len(args) <= 2 ||
		(op == "put" || op == "get") && len(args) >= 2 && len(args) <= 3 ||
		(op == "guests" || op == "api") && len(args) == 1 || (op == "image" || op == "import" || op == "export") && len(args) == 3 || op == "run" && len(args) > 1 || op == "update" && len(args) <= 2 || op == "console" && len(args) == 1 ||
		(op == "start" || op == "stop" || op == "console" || op == "logs") && len(args) == 2
	switch {
	case op == "login" && len(args) <= 3:
		return login(args[1:])
	case op == "logout" && len(args) == 1:
		return logout()
	case !valid:
		return errors.New(usage)
	}
	// The machine forgets all sessions when it starts again.
	c, password, err := connect(op == "update" && len(args) == 2)
	if err != nil {
		return err
	}
	switch op {
	case "files", "put", "get":
		return c.fileCommand(op, args[1:])
	case "guests":
		return c.guests()
	case "disks":
		return c.disks(os.Stdout)
	case "timmy":
		return c.terminal(nil, timmyCommand(args))
	case "api":
		return c.api()
	case "image":
		return c.image(args[1], args[2])
	case "import":
		return c.importVolume(args[1], args[2])
	case "export":
		return c.exportVolume(args[1], args[2])
	case "update":
		return c.update(args[1:], password)
	case "console":
		return c.terminal(args[1:], "")
	case "start", "stop":
		_, err := c.text("POST", "/v1/guests/"+url.PathEscape(args[1])+"/"+op, "")
		return err
	}
	line := strings.Join(args[1:], " ")
	if op == "run" && args[1] == "timmy" {
		line = timmyCommand(args[1:])
	}
	if op == "logs" {
		line = "log " + args[1]
	}
	out, err := c.text("POST", "/v1/command", line)
	fmt.Print(out)
	return err
}

// Preserve arguments already split by the caller's shell. Capybara's
// Timmy parser does not perform command or variable expansion.
func timmyCommand(args []string) string {
	words := slices.Clone(args)
	for i, v := range words {
		if len(v) == 0 || strings.ContainsAny(v, " '\"\\") {
			words[i] = "'" + strings.ReplaceAll(v, "'", "'\\''") + "'"
		}
	}
	return strings.Join(words, " ")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		var status console.ExitStatus
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
		if !errors.Is(err, console.ErrCommand) {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(1)
	}
}
