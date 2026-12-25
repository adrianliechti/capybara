package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// machine is what this computer keeps after a login: never the password.
type machine struct {
	Certificate string `json:"certificate"` // its SHA-256 hash in hexadecimal
	Session     string `json:"session"`
}

// machines are those that somebody logged in to, by address.
type machines struct {
	Last     string              `json:"last"` // the one that commands go to
	Machines map[string]*machine `json:"machines"`
	path     string
}

func load() (*machines, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	m := &machines{path: filepath.Join(dir, "capybara", "machines.json")}
	b, err := os.ReadFile(m.path)
	if err == nil {
		err = json.Unmarshal(b, m)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s: %w", m.path, err)
	}
	if m.Machines == nil {
		m.Machines = map[string]*machine{}
	}
	return m, nil
}

// save replaces the file at once, which only this user can read.
func (m *machines) save() error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(m.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "machines-*") // with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(b, '\n'))
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), m.path)
}

// hostPort reads an address as people type or copy it.
func hostPort(address string) (string, error) {
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Path != "" && u.Path != "/" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("the address must be like 192.168.1.20 or https://192.168.1.20:8443")
	}
	port := u.Port()
	if port == "" {
		port = "8443"
	}
	return net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

// readPrint takes a fingerprint with or without colons and spaces.
func readPrint(text string) (string, error) {
	text = strings.ToLower(strings.NewReplacer(":", "", " ", "", "\n", "").Replace(text))
	if b, err := hex.DecodeString(text); err != nil || len(b) != sha256.Size {
		return "", errors.New("a fingerprint has 64 hexadecimal digits")
	}
	return text, nil
}

// showPrint writes it in two lines, as Capybara does.
func showPrint(print string) string {
	var b strings.Builder
	for i := 0; i+1 < len(print); i += 2 {
		if i == len(print)/2 {
			b.WriteByte('\n')
		} else if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(strings.ToUpper(print[i : i+2]))
	}
	return b.String()
}

// newClient accepts exactly the server that has this certificate. The check
// comes with every handshake, before a password or session leaves this computer.
func newClient(address, print, session string) *client {
	config := &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // the hash replaces names and authorities
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 {
				return errors.New("no certificate")
			}
			if sum := sha256.Sum256(state.PeerCertificates[0].Raw); hex.EncodeToString(sum[:]) != print {
				return errOther
			}
			return nil
		},
	}
	return &client{base: "https://" + address, session: session, http: &http.Client{Transport: &http.Transport{
		TLSClientConfig:   config,
		ForceAttemptHTTP2: true, // one connection for a console's two directions
	}}}
}

var errOther = errors.New("this machine shows another certificate than at the login. Compare it with the one that api shows on the machine, and use capy login again")

// printOf asks a server for its certificate, and tells it nothing.
func printOf(address string) (string, error) {
	dialer := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	sum := sha256.Sum256(conn.(*tls.Conn).ConnectionState().PeerCertificates[0].Raw)
	return hex.EncodeToString(sum[:]), nil
}

// logIn gets a session for the password.
func (c *client) logIn(ctx context.Context, password string) error {
	body, _ := json.Marshal(map[string]any{"password": password, "program": true})
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/v1/session", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var in struct{ Session string }
	if err := json.NewDecoder(resp.Body).Decode(&in); err != nil || in.Session == "" {
		return errors.New("the server did not start a session")
	}
	c.session = in.Session
	return nil
}

// typed reads what people type. A script can send lines instead.
var typed = bufio.NewReader(os.Stdin)

func isTerminal() bool {
	_, err := stty("-g")
	return err == nil
}

func readLine(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	text, err := typed.ReadString('\n')
	if err == io.EOF && text != "" {
		err = nil
	}
	return strings.TrimRight(text, "\r\n"), err
}

// askPassword takes CAPYBARA_PASSWORD, or asks without showing the answer.
func askPassword(address string) (string, error) {
	if text := os.Getenv("CAPYBARA_PASSWORD"); text != "" {
		return text, nil
	}
	state, err := stty("-g")
	if err != nil {
		return "", fmt.Errorf("log in to %s first: capy login, or set CAPYBARA_PASSWORD", address)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(stop)
	go func() {
		if _, ok := <-stop; ok {
			stty(state)
			fmt.Fprintln(os.Stderr)
			os.Exit(1)
		}
	}()
	if _, err := stty("-echo"); err != nil {
		return "", err
	}
	defer fmt.Fprintln(os.Stderr)
	defer stty(state)
	return readLine("Password for " + address + ": ")
}

// login trusts the certificate of a machine and starts a session there.
func login(args []string) error {
	m, err := load()
	if err != nil {
		return err
	}
	address := m.Last
	if len(args) > 0 {
		if address, err = hostPort(args[0]); err != nil {
			return err
		}
	} else if address == "" {
		return errors.New("which machine? capy login ADDRESS, see api in Capybara's shell")
	}
	print, err := printOf(address)
	if err != nil {
		return err
	}
	switch known := m.Machines[address]; {
	case len(args) > 1:
		want, err := readPrint(args[1])
		if err != nil {
			return err
		}
		if want != print {
			return fmt.Errorf("do not log in there: %s shows another certificate, with the fingerprint\n%s", address, showPrint(print))
		}
	case known != nil && known.Certificate == print:
	default:
		if known != nil {
			fmt.Fprintf(os.Stderr, "%s shows ANOTHER certificate than before. Somebody may be in between.\n", address)
		}
		fmt.Fprintf(os.Stderr, "The SHA-256 fingerprint of the certificate of %s is\n%s\n", address, showPrint(print))
		if !isTerminal() {
			return errors.New("give the fingerprint that api shows on the machine: capy login ADDRESS FINGERPRINT")
		}
		answer, err := readLine("Does api show the same on the machine? Type yes to go on: ")
		if err != nil || strings.ToLower(strings.TrimSpace(answer)) != "yes" {
			return errors.New("not logged in")
		}
	}
	password, err := askPassword(address)
	if err != nil {
		return err
	}
	c := newClient(address, print, "")
	if err := c.logIn(context.Background(), password); err != nil {
		return err
	}
	m.Last, m.Machines[address] = address, &machine{print, c.session}
	if err := m.save(); err != nil {
		return err
	}
	fmt.Printf("Logged in to %s.\n", address)
	return nil
}

// logout ends the session, and forgets it even if the machine is gone.
func logout() error {
	m, address, err := chosen()
	if err != nil {
		return err
	}
	known := m.Machines[address]
	c := newClient(address, known.Certificate, known.Session)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = c.textContext(ctx, "DELETE", "/v1/session", "")
	if no := (refused{}); errors.As(err, &no) && no.code == http.StatusUnauthorized {
		err = nil // it was over
	}
	known.Session = ""
	return errors.Join(err, m.save())
}

// chosen is the machine in CAPYBARA, or the one of the last login.
func chosen() (*machines, string, error) {
	m, err := load()
	if err != nil {
		return nil, "", err
	}
	address := m.Last
	if text := os.Getenv("CAPYBARA"); text != "" {
		if address, err = hostPort(text); err != nil {
			return nil, "", err
		}
	}
	if m.Machines[address] == nil {
		if address == "" {
			address = "ADDRESS"
		}
		return nil, "", errors.New("log in first: capy login " + address)
	}
	return m, address, nil
}

// connect returns a client with a session. If the last one is over, it asks for
// the password. It always does if the caller needs that for later.
func connect(needed bool) (*client, string, error) {
	m, address, err := chosen()
	if err != nil {
		return nil, "", err
	}
	known := m.Machines[address]
	c := newClient(address, known.Certificate, known.Session)
	if !needed {
		_, err := c.text("GET", "/v1/session", "")
		if no := (refused{}); !errors.As(err, &no) || no.code != http.StatusUnauthorized {
			return c, "", err
		}
	}
	password, err := askPassword(address)
	if err != nil {
		return nil, "", err
	}
	if err := c.logIn(context.Background(), password); err != nil {
		return nil, "", err
	}
	known.Session = c.session
	return c, password, m.save()
}
