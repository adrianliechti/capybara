// Command capy manages a Capybara machine from another computer. The shell
// command "api" on Capybara prints the address, which goes into the
// environment variable CAPYBARA.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const usage = `usage: capy guests                 list what runs
       capy start NAME             start the guest of NAME.vm
       capy stop NAME              end a guest at once, like a power loss
       capy console                use Capybara's shell, exit leaves
       capy console NAME           use the console of a guest, Ctrl-T leaves
       capy logs NAME              show its last output
       capy image NAME FILE        store a program that starts guests
       capy import NAME FILE       copy a raw disk to a new volume
       capy export NAME FILE       copy a volume that no guest uses to a new file
       capy web                    show the address for a browser, and the fingerprint
                                   of the certificate that it should show
       capy run COMMAND...         run a command of Capybara's shell, such as
                                   volume create web 8192
                                   write web.vm image=debian disk=web forward=8080:80
       capy update                 show the versions of Capybara itself
       capy update FILE            send a new one, and wait whether it works
       capy update switch          go back to the other one

Set CAPYBARA to the address that Capybara's command api prints.`

type client struct {
	base  string
	token string
	http  *http.Client
}

// dial accepts exactly the server whose key has the hash in the address.
func dial(address string) (*client, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("invalid address in CAPYBARA")
	}
	token, pin, _ := strings.Cut(u.Fragment, ".")
	want, err := hex.DecodeString(pin)
	if u.Scheme != "https" || u.Host == "" || token == "" || err != nil || len(want) != sha256.Size {
		return nil, errors.New("CAPYBARA must be https://ADDRESS:8443#TOKEN.PIN, see api in Capybara's shell")
	}
	config := &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The pin replaces names and authorities. It is checked for every
		// handshake, before the token leaves this computer.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("no certificate")
			}
			return verify(state.PeerCertificates[0], want)
		},
	}
	return &client{"https://" + u.Host, token, &http.Client{Transport: &http.Transport{
		TLSClientConfig:   config,
		ForceAttemptHTTP2: true, // one connection for a console's two directions
	}}}, nil
}

func verify(cert *x509.Certificate, want []byte) error {
	got := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if subtle.ConstantTimeCompare(got[:], want) != 1 {
		return errors.New("the server has another key than the address says")
	}
	return nil
}

// refused is what the service says when it does not do something.
type refused string

func (r refused) Error() string { return string(r) }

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
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, refused(strings.TrimSpace(string(text)))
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
	return string(b), err
}

type guest struct {
	ID       int    `json:"id"` // zero if it does not run
	Name     string `json:"name"`
	State    string `json:"state"`
	StartsIn int    `json:"starts_in_s"`
	CPU      uint64 `json:"cpu_ms"`
	Memory   uint64 `json:"memory_bytes"`
	// Address is that of a guest with one of its own.
	Address string `json:"address"`
}

func (c *client) list() ([]guest, error) {
	text, err := c.text("GET", "/v1/guests", "")
	if err != nil {
		return nil, err
	}
	var list []guest
	err = json.Unmarshal([]byte(text), &list)
	return list, err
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
	}
	return nil
}

// web prints what a browser needs, except for the token. The server has shown
// that it has the right key, so its certificate is the one to compare with.
func (c *client) web() error {
	resp, err := c.do("GET", "/v1/session", nil, 0)
	if err != nil {
		return err
	}
	resp.Body.Close()
	sum := sha256.Sum256(resp.TLS.PeerCertificates[0].Raw)
	fmt.Printf("%s\nSHA-256 fingerprint of the certificate: % X\n", c.base, sum)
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
	valid := (op == "guests" || op == "web") && len(args) == 1 || (op == "image" || op == "import" || op == "export") && len(args) == 3 || op == "run" && len(args) > 1 || op == "update" && len(args) <= 2 || op == "console" && len(args) == 1 ||
		(op == "start" || op == "stop" || op == "console" || op == "logs") && len(args) == 2
	if !valid {
		return errors.New(usage)
	}
	c, err := dial(os.Getenv("CAPYBARA"))
	if err != nil {
		return err
	}
	switch op {
	case "guests":
		return c.guests()
	case "web":
		return c.web()
	case "image":
		return c.image(args[1], args[2])
	case "import":
		return c.importVolume(args[1], args[2])
	case "export":
		return c.exportVolume(args[1], args[2])
	case "update":
		return c.update(args[1:])
	case "console":
		return c.terminal(args[1:])
	case "start", "stop":
		_, err := c.text("POST", "/v1/guests/"+url.PathEscape(args[1])+"/"+op, "")
		return err
	}
	line := strings.Join(args[1:], " ")
	if op == "logs" {
		line = "log " + args[1]
	}
	out, err := c.text("POST", "/v1/command", line)
	fmt.Print(out)
	return err
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
