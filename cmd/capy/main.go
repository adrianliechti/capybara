// Command capy manages a Capybara machine from another computer. The shell
// command "api" on Capybara prints the address, which goes into the
// environment variable CAPYBARA.
package main

import (
	"bytes"
	"compress/gzip"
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
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const usage = `usage: capy guests                 list what runs
       capy start NAME             start the guest of NAME.vm
       capy stop NAME              end a guest at once, like a power loss
       capy console NAME           use its console, Ctrl-T leaves
       capy logs NAME              show its last output
       capy image NAME FILE        store a program that starts guests
       capy import NAME FILE       copy a raw disk to a new volume
       capy export NAME FILE       copy a volume that no guest uses to a new file
       capy run COMMAND...         run a command of Capybara's shell, such as
                                   volume create web 8192
                                   write web.vm image=debian disk=web forward=8080:80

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
		return nil, errors.New(strings.TrimSpace(string(text)))
	}
	return resp, nil
}

func (c *client) text(method, path, body string) (string, error) {
	resp, err := c.do(method, path, strings.NewReader(body), 0)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func (c *client) guests() error {
	text, err := c.text("GET", "/v1/guests", "")
	if err != nil {
		return err
	}
	var list []struct {
		Name   string `json:"name"`
		CPU    uint64 `json:"cpu_ms"`
		Memory uint64 `json:"memory_bytes"`
	}
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		return err
	}
	fmt.Printf("%-20s %10s %12s\n", "NAME", "CPU", "MEMORY")
	for _, g := range list {
		fmt.Printf("%-20s %9.1fs %8d MiB\n", g.Name, float64(g.CPU)/1000, g.Memory>>20)
	}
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

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func (c *client) console(name string, in io.Reader, out io.Writer) error {
	path := "/v1/guests/" + url.PathEscape(name) + "/console"
	// Have the connection before both directions want it.
	if _, err := c.text("GET", "/v1/guests", ""); err != nil {
		return err
	}
	done := make(chan error, 2)
	go func() {
		next := "0"
		for {
			resp, err := c.do("GET", path+"?from="+next, nil, 0)
			if err != nil {
				done <- err
				return
			}
			_, err = io.Copy(out, resp.Body)
			resp.Body.Close()
			if err != nil {
				done <- err
				return
			}
			next = resp.Header.Get("Next")
		}
	}()
	go func() {
		b := make([]byte, 1024)
		for {
			n, err := in.Read(b)
			text := b[:n]
			leave := bytes.IndexByte(text, 20) // Ctrl-T
			if leave >= 0 {
				text = text[:leave]
			}
			if len(text) > 0 {
				if _, err := c.text("POST", path, string(text)); err != nil {
					done <- err
					return
				}
			}
			if leave >= 0 {
				done <- nil
				return
			}
			if err != nil {
				if err == io.EOF {
					time.Sleep(time.Second) // the answer to the last line
					err = nil
				}
				done <- err
				return
			}
		}
	}()
	return <-done
}

func (c *client) terminal(name string) error {
	if state, err := stty("-g"); err == nil {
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
	err := c.console(name, os.Stdin, os.Stdout)
	fmt.Print("\r\n")
	return err
}

func run(args []string) error {
	op := ""
	if len(args) > 0 {
		op = args[0]
	}
	valid := op == "guests" && len(args) == 1 || (op == "image" || op == "import" || op == "export") && len(args) == 3 || op == "run" && len(args) > 1 ||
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
	case "image":
		return c.image(args[1], args[2])
	case "import":
		return c.importVolume(args[1], args[2])
	case "export":
		return c.exportVolume(args[1], args[2])
	case "console":
		return c.terminal(args[1])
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
