// Package cloud learns from the cloud that a server runs in who may log in to
// it, and what its name is. Each cloud has a small adapter. What it returns is
// checked here, since it decides about access to the machine.
package cloud

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	maxAnswer = 256 << 10
	maxKeys   = 64
	maxID     = 64
	maxName   = 63
)

// Hardware is what the firmware says about the machine (SMBIOS type 1). It
// comes from the host of a virtual machine and not from its network.
type Hardware struct {
	Vendor, Serial string
}

// Instance is one server. A copy of its disk in another server has another ID.
type Instance struct {
	ID   string
	Name string   // for the host, or empty
	Keys []string // lines for authorized_keys, without options
}

// ErrNone says that the cloud has nothing at a URL.
var ErrNone = errors.New("not found")

// Get returns the answer to a request for a URL.
type Get func(ctx context.Context, url string) ([]byte, error)

type source struct {
	vendor string
	read   func(ctx context.Context, get Get, h Hardware) (*Instance, error)
}

var sources = []source{{"Hetzner", hetzner}}

func find(h Hardware) *source {
	for i := range sources {
		if sources[i].vendor == h.Vendor {
			return &sources[i]
		}
	}
	return nil
}

// Known tells whether the machine is a server in a cloud with an adapter.
// Others must not ask, as anybody in their network could answer.
func Known(h Hardware) bool { return find(h) != nil }

// Read asks the cloud about this server.
func Read(ctx context.Context, get Get, h Hardware) (*Instance, error) {
	s := find(h)
	if s == nil {
		return nil, errors.New("this machine is in no known cloud")
	}
	in, err := s.read(ctx, get, h)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.vendor, err)
	}
	if !validID(in.ID) {
		return nil, fmt.Errorf("%s: the server has no usable ID", s.vendor)
	}
	in.Name = hostName(in.Name)
	in.Keys, err = cleanKeys(in.Keys)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.vendor, err)
	}
	return in, nil
}

// HTTP makes a Get with a client. A redirect could lead to somebody else.
func HTTP(c *http.Client) Get {
	own := *c
	own.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context, url string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return nil, err
		}
		resp, err := own.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		switch resp.StatusCode {
		case http.StatusOK:
		case http.StatusNoContent, http.StatusNotFound:
			return nil, ErrNone
		default:
			return nil, fmt.Errorf("HTTP %s", resp.Status)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
		if err == nil && len(b) > maxAnswer {
			err = errors.New("the answer is too long")
		}
		return b, err
	}
}

func validID(id string) bool {
	if id == "" || len(id) > maxID {
		return false
	}
	for _, c := range []byte(id) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// hostName returns the first label of a name, or nothing if it is not one.
func hostName(name string) string {
	name, _, _ = strings.Cut(strings.ToLower(name), ".")
	if name == "" || len(name) > maxName || name[0] == '-' || name[len(name)-1] == '-' {
		return ""
	}
	for _, c := range []byte(name) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return ""
		}
	}
	return name
}

// cleanKeys writes the keys anew, so that nothing else gets into the file. One
// that is not understood is an error, and nobody is left out unnoticed.
func cleanKeys(lines []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		key, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil || len(options) != 0 || len(rest) != 0 || strings.ContainsAny(line, "\r\n") {
			return nil, errors.New("an SSH key is not usable")
		}
		if _, cert := key.(*ssh.Certificate); cert {
			return nil, errors.New("an SSH key is a certificate")
		}
		print := ssh.FingerprintSHA256(key)
		if seen[print] {
			continue
		}
		seen[print] = true
		text := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
		if comment = printable(comment); comment != "" {
			text += " " + comment
		}
		out = append(out, text)
	}
	if len(out) > maxKeys {
		return nil, errors.New("there are too many SSH keys")
	}
	return out, nil
}

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s)
}

// Step is what to do with an instance on a machine.
type Step int

const (
	Nothing Step = iota
	Remember
	Adopt // the keys and the name
	Renew // also make a new host key, since this disk is a copy
)

// Next decides that. last is the ID from an earlier start, or empty, and used
// says that the machine has a password or keys already. Such a machine was set
// up before Capybara knew about clouds, so nobody new gets access to it.
func Next(id, last string, used bool) Step {
	switch {
	case id == last:
		return Nothing
	case last != "":
		return Renew
	case used:
		return Remember
	}
	return Adopt
}

// Merge adds the keys that a file does not have yet.
func Merge(file []byte, keys []string) []byte {
	have := map[string]bool{}
	for line := range strings.Lines(string(file)) {
		if key, _, options, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil && len(options) == 0 {
			have[ssh.FingerprintSHA256(key)] = true
		}
	}
	out := append([]byte(nil), file...)
	for _, line := range keys {
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil || have[ssh.FingerprintSHA256(key)] {
			continue
		}
		if len(out) != 0 && out[len(out)-1] != '\n' {
			out = append(out, '\n')
		}
		out = append(append(out, line...), '\n')
	}
	return out
}
