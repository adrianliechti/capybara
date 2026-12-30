// Package mole connects Capybara to a Mole controller, which gives people
// temporary access to machines. The machine only makes outbound connections.
// Whoever has a grant gets a session of the SSH server through them, so there
// is no need for an open port, a password or a saved public key.
//
// It speaks the protocol of the agent in github.com/adrianliechti/mole. That
// agent makes an account for each grant. Capybara has only root, so a grant
// here is nothing but the permission to open sessions, and it ends with them.
package mole

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Identity is what enrolling leaves on the machine. CA and Certificate are DER.
type Identity struct {
	URL         string // of the controller, for agents
	Resource    string // this machine's ID there
	GrantKey    ed25519.PublicKey
	CA          []byte
	Key         ed25519.PrivateKey
	Certificate []byte // renewed all the time, for the same key
}

const (
	// renewBefore and renewGrace follow the controller, whose certificates
	// for machines are valid for a day.
	renewBefore = 6 * time.Hour
	renewGrace  = 7 * 24 * time.Hour

	requestTimeout = 15 * time.Second
)

// agentProtocols mark the connections, so that a proxy in front of the
// controller can pass them through on its HTTPS port.
var agentProtocols = []string{"mole-agent", "http/1.1"}

// ErrRejected means that asking again with the same token is of no use.
var ErrRejected = errors.New("the token is wrong, was used or has expired. Create another enrollment")

// Dial opens a TCP connection.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

func origin(text string) (string, error) {
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the address must be like https://mole.example.com")
	}
	return "https://" + u.Host, nil
}

// Check returns an error if the identity is not a complete one.
func (i *Identity) Check() error {
	bad := errors.New("the enrollment is damaged")
	if at, err := origin(i.URL); err != nil || at != i.URL || !hexadecimal(i.Resource, 32) ||
		len(i.GrantKey) != ed25519.PublicKeySize || len(i.Key) != ed25519.PrivateKeySize {
		return bad
	}
	if _, err := x509.ParseCertificate(i.CA); err != nil {
		return bad
	}
	c, err := x509.ParseCertificate(i.Certificate)
	if err != nil {
		return bad
	}
	if key, ok := c.PublicKey.(ed25519.PublicKey); !ok || !key.Equal(i.Key.Public()) {
		return bad
	}
	return nil
}

// HostKey is the key of the SSH sessions. It belongs to the enrollment, and
// the controller tells clients about it.
func (i *Identity) HostKey() (ssh.Signer, error) {
	seed, err := hkdf.Key(sha256.New, i.Key.Seed(), nil, "capybara mole ssh host key", ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed))
}

func request(key ed25519.PrivateKey, name string) (string, error) {
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: name}}, key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})), err
}

func certificate(text string) ([]byte, error) {
	p, _ := pem.Decode([]byte(text))
	if p == nil || p.Type != "CERTIFICATE" {
		return nil, errors.New("the controller sent no certificate")
	}
	return p.Bytes, nil
}

// client never follows redirects. They could take a token elsewhere.
func client(dial Dial, tc *tls.Config) *http.Client {
	secure := func(ctx context.Context, network, address string) (net.Conn, error) {
		c, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		// net/http drops the protocols for a WebSocket, and with them the mark.
		tc := tc.Clone()
		if tc.ServerName, _, err = net.SplitHostPort(address); err != nil {
			c.Close()
			return nil, err
		}
		t := tls.Client(c, tc)
		if err := t.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, err
		}
		return t, nil
	}
	return &http.Client{
		Timeout:       requestTimeout,
		Transport:     &http.Transport{DialTLSContext: secure, IdleConnTimeout: time.Minute},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type httpStatus int

func (s httpStatus) Error() string {
	return fmt.Sprintf("the controller answered with HTTP %d", int(s))
}

func post(ctx context.Context, c *http.Client, address string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", address, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	r, err := c.Do(req)
	if err != nil {
		var e *url.Error
		if errors.As(err, &e) {
			err = e.Err // whoever reads it knows the address
		}
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return httpStatus(r.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(out)
}

// Join enrolls the machine with a token that works once. With the controller's
// own CA it asks the listener for agents, else the console, which must have a
// certificate that one of the roots has signed.
func Join(ctx context.Context, dial Dial, roots *x509.CertPool, server, token string, ca []byte) (*Identity, error) {
	server, err := origin(server)
	if err != nil {
		return nil, err
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, NextProtos: []string{"http/1.1"}}
	path := "/api/enroll"
	if len(ca) != 0 {
		tc.RootCAs, tc.NextProtos, path = x509.NewCertPool(), agentProtocols, "/agent/enroll"
		if !tc.RootCAs.AppendCertsFromPEM(ca) {
			return nil, errors.New("the CA file has no certificate")
		}
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := request(key, "mole-agent")
	if err != nil {
		return nil, err
	}
	c := client(dial, tc)
	defer c.CloseIdleConnections()
	var out struct {
		Kind        string `json:"kind"`
		ResourceID  string `json:"resource_id"`
		Certificate string `json:"certificate"`
		CA          string `json:"ca"`
		GrantKey    []byte `json:"grant_key"`
		AgentURL    string `json:"agent_url"`
	}
	err = post(ctx, c, server+path, map[string]string{"token": token, "csr": csr}, &out)
	if errors.Is(err, httpStatus(http.StatusUnauthorized)) {
		return nil, ErrRejected
	} else if err != nil {
		return nil, err
	}
	// From here on the token is used up, so no error is worth another try.
	if out.Kind != kind {
		return nil, fmt.Errorf("%w. The enrollment was for %q, and Capybara needs one for Linux", ErrRejected, out.Kind)
	}
	i := &Identity{Resource: out.ResourceID, GrantKey: out.GrantKey, Key: key}
	if i.URL, err = origin(out.AgentURL); err == nil {
		if i.CA, err = certificate(out.CA); err == nil {
			if i.Certificate, err = certificate(out.Certificate); err == nil {
				err = i.Check()
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w. The answer was not usable: %v", ErrRejected, err)
	}
	return i, nil
}

// Files are the identity as the lines that the machine saves. The first one
// completes it, so it has to be written last and removed first.
var Files = [...]string{"etc/mole/conf", "etc/mole/ca", "etc/mole/key", "etc/mole/cert"}

type settings struct {
	URL      string `json:"url"`
	Resource string `json:"resource"`
	GrantKey []byte `json:"grant_key"`
}

// Lines returns the text of each of the Files.
func (i *Identity) Lines() ([len(Files)]string, error) {
	conf, err := json.Marshal(settings{i.URL, i.Resource, i.GrantKey})
	text := base64.StdEncoding.EncodeToString
	return [...]string{text(conf), text(i.CA), text(i.Key.Seed()), text(i.Certificate)}, err
}

// Parse is the reverse of Lines.
func Parse(lines [len(Files)]string) (*Identity, error) {
	var raw [len(Files)][]byte
	for n, line := range lines {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(line))
		if err != nil || len(b) == 0 {
			return nil, fmt.Errorf("the enrollment is damaged: %s", Files[n])
		}
		raw[n] = b
	}
	var s settings
	if json.Unmarshal(raw[0], &s) != nil || len(raw[2]) != ed25519.SeedSize {
		return nil, errors.New("the enrollment is damaged")
	}
	i := &Identity{URL: s.URL, Resource: s.Resource, GrantKey: s.GrantKey, CA: raw[1], Key: ed25519.NewKeyFromSeed(raw[2]), Certificate: raw[3]}
	return i, i.Check()
}
