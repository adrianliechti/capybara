package mole

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

// Agent keeps a machine connected to its controller.
type Agent struct {
	*Identity
	Dial    Dial
	Name    string // of the machine
	Version string
	Facts   any // about the machine, only for people to read

	// Save keeps the identity after its certificate was renewed.
	Save func(*Identity) error
	// Serve runs an SSH session for one user with one key, until it ends or
	// the context does. It closes the connection.
	Serve func(ctx context.Context, c net.Conn, host ssh.Signer, user string, key ssh.PublicKey)
	// Ports returns the ports that somebody has enabled on this machine, and
	// Open connects to one of them. The answer can change at any time.
	Ports func() ([]Port, error)
	Open  func(ctx context.Context, port int) (net.Conn, error)
	// Status hears how the connection is, whenever that changes.
	Status func(string)
	// Audit hears who gets access and who uses it.
	Audit func(string)

	client *http.Client
	host   ssh.Signer
	every  time.Duration
	last   string

	mu       sync.Mutex
	accesses map[string]*access // by the ID of their grant
	sessions map[string]bool    // by the ID of their connection, true for a shell
	ports    []Port
	active   sync.WaitGroup
}

// access is a grant that this machine knows of. Its context is the permission.
// The deadline counts from when the grant arrived, so setting the clock back
// later makes none last longer. One that ended never comes back.
type access struct {
	grant    Grant
	key      ssh.PublicKey
	ctx      context.Context
	cancel   context.CancelFunc
	sessions int
	problem  string
	assigned bool
	used     bool // a port, which the log tells only once
}

const (
	pollEvery    = 3 * time.Second
	slowest      = 30 * time.Second
	pollTunnels  = time.Second // while somebody may open the next connection
	maxSessions  = 8           // shells
	maxTunnels   = 64          // connections to ports
	maxAccesses  = 400         // the controller takes 500 reports
	stateActive  = "active"
	stateEnding  = "revoking"
	stateCleaned = "cleaned"
)

// What ends the connection for good.
var (
	ErrUnenrolled = errors.New("the controller has removed this machine")
	ErrExpired    = errors.New("the machine was offline for too long")
)

type report struct {
	GrantID string `json:"grant_id"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	OSID    string `json:"os_id,omitempty"`
}

// Port is one that Mole offers.
type Port struct {
	Number int
	Name   string
}

// ParsePorts reads lines such as 8080=Shop or 5432.
func ParsePorts(text string) ([]Port, error) {
	var list []Port
	for item := range strings.Lines(text) {
		item = strings.TrimSuffix(item, "\n")
		number, name, _ := strings.Cut(item, "=")
		n, err := strconv.ParseUint(number, 10, 16)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("%q is not a port", number)
		}
		if name == "" {
			name = "TCP port " + number
		}
		list = append(list, Port{int(n), name})
	}
	return list, nil
}

type shellService struct {
	Profile string `json:"profile"`
}

type portService struct {
	Protocol string `json:"protocol"`
	Number   int    `json:"number"`
}

type service struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Shell *shellService `json:"shell,omitempty"`
	Port  *portService  `json:"port,omitempty"`
}

type heartbeat struct {
	Kind       string    `json:"kind"`
	OS         string    `json:"os"`
	Services   []service `json:"services"`
	Hostname   string    `json:"hostname"`
	Version    string    `json:"version"`
	HostKey    string    `json:"host_key"`
	Reports    []report  `json:"reports"`
	ReportedAt time.Time `json:"reported_at"`
	SentAt     time.Time `json:"sent_at"`
	Facts      any       `json:"facts,omitempty"`
}

type assignment struct {
	Token  string `json:"token"`
	Revoke bool   `json:"revoke"`
}

type connection struct {
	Protocol string `json:"protocol"`
	ID       string `json:"id"`
	GrantID  string `json:"grant_id"`
}

type answer struct {
	Unenrolled  bool         `json:"unenrolled"`
	Assignments []assignment `json:"assignments"`
	Connections []connection `json:"connections"`
}

// Run returns once the machine is no longer enrolled, or the context ends. No
// session outlives it.
func (a *Agent) Run(ctx context.Context) error {
	if err := a.Check(); err != nil {
		return err
	}
	var err error
	if a.host, err = a.HostKey(); err != nil {
		return err
	}
	if a.every == 0 {
		a.every = pollEvery
	}
	ca, err := x509.ParseCertificate(a.CA)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	if a.Ports == nil {
		a.Ports = func() ([]Port, error) { return nil, nil }
	}
	a.accesses, a.sessions = map[string]*access{}, map[string]bool{}
	a.client = client(a.Dial, &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, NextProtos: agentProtocols,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return &tls.Certificate{Certificate: [][]byte{a.Certificate}, PrivateKey: a.Key}, nil
		}})
	ctx, cancel := context.WithCancel(ctx)
	defer a.client.CloseIdleConnections()
	defer a.active.Wait()
	defer cancel()
	wait, facts := a.every, a.Facts
	for {
		changed := false
		err := a.renew(ctx)
		if err == nil {
			changed, err = a.sync(ctx, facts)
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrUnenrolled), errors.Is(err, ErrExpired):
			return err
		case errors.Is(err, httpStatus(http.StatusUnauthorized)):
			// An idle connection still has the certificate it started with.
			a.client.CloseIdleConnections()
			a.status("The controller refuses this machine. It may be unenrolled there.")
		case err != nil:
			a.client.CloseIdleConnections()
			a.status("No connection to " + a.URL + ": " + err.Error())
		default:
			a.status("Connected to " + a.URL)
			wait, facts = a.every, nil
			if a.tunnels() {
				wait = min(wait, pollTunnels)
			}
			if changed {
				continue // somebody waits for this access
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
		if err != nil {
			wait = min(2*wait, max(slowest, a.every))
		}
	}
}

func (a *Agent) status(text string) {
	if text != a.last {
		a.last = text
		a.Status(text)
	}
}

// renew replaces the certificate long before it ends. The controller also takes
// one that ended some days ago, but for nothing else.
func (a *Agent) renew(ctx context.Context) error {
	c, err := x509.ParseCertificate(a.Certificate)
	if err != nil {
		return err
	}
	left := time.Until(c.NotAfter)
	if left > renewBefore {
		return nil
	}
	if left < -renewGrace {
		return ErrExpired
	}
	fresh, err := a.rotate(ctx)
	if err != nil {
		if left > 0 && !errors.Is(err, httpStatus(http.StatusUnauthorized)) {
			return nil // there is time to try again
		}
		return err
	}
	next := *a.Identity
	next.Certificate = fresh
	if err := next.Check(); err != nil {
		return err
	}
	if err := a.Save(&next); err != nil && left > 0 {
		a.Audit("Cannot save the new certificate: " + err.Error())
	}
	a.mu.Lock()
	a.Certificate = fresh
	a.mu.Unlock()
	a.client.CloseIdleConnections()
	return nil
}

func (a *Agent) rotate(ctx context.Context) ([]byte, error) {
	csr, err := request(a.Key, a.Resource)
	if err != nil {
		return nil, err
	}
	var out struct {
		Certificate string `json:"certificate"`
	}
	if err := post(ctx, a.client, a.URL+"/agent/rotate", map[string]string{"csr": csr}, &out); err != nil {
		return nil, err
	}
	return certificate(out.Certificate)
}

// sync tells the controller what is true here and hears what should be. It
// returns true if the controller does not know the latest yet.
func (a *Agent) sync(ctx context.Context, facts any) (bool, error) {
	a.offer()
	services := []service{{ID: profile, Name: "Root shell", Shell: &shellService{profile}}}
	for _, p := range a.ports {
		services = append(services, service{ID: fmt.Sprint("tcp:", p.Number), Name: p.Name, Port: &portService{"tcp", p.Number}})
	}
	now := time.Now().UTC()
	in := heartbeat{
		Kind: kind, OS: kind, Hostname: a.Name, Version: a.Version, Facts: facts,
		Services:   services,
		HostKey:    strings.TrimSpace(string(ssh.MarshalAuthorizedKey(a.host.PublicKey()))),
		ReportedAt: now, SentAt: now,
	}
	before := a.reports()
	in.Reports = before
	var out answer
	if err := post(ctx, a.client, a.URL+"/agent/sync", in, &out); err != nil {
		return false, err
	}
	if out.Unenrolled {
		return false, ErrUnenrolled
	}
	a.assign(ctx, out.Assignments)
	for _, c := range out.Connections {
		a.connect(c)
	}
	after := a.reports()
	if len(after) != len(before) {
		return true, nil
	}
	known := map[string]string{}
	for _, r := range before {
		known[r.GrantID] = r.State
	}
	for _, r := range after {
		if known[r.GrantID] != r.State {
			return true, nil
		}
	}
	return false, nil
}

func (a *Agent) reports() []report {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := []report{}
	for id, x := range a.accesses {
		if !x.assigned {
			continue // the controller knows that it ended
		}
		r := report{GrantID: id, State: stateActive, OSID: "0"}
		if x.ctx.Err() != nil {
			r = report{GrantID: id, State: stateEnding, Error: x.problem}
			if x.sessions == 0 {
				r.State = stateCleaned
			}
		}
		list = append(list, r)
	}
	return list
}

// offer reads the ports again. Without an answer there are none. Access to one
// that is gone ends, with its connections.
func (a *Agent) offer() {
	ports, err := a.Ports()
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		ports = nil
	}
	a.ports = ports
	for _, x := range a.accesses {
		if x.ctx.Err() == nil && !a.offers(&x.grant) {
			x.problem = errPort.Error()
			x.cancel()
		}
	}
}

var errPort = errors.New("the port is not enabled on this machine")

func (a *Agent) offers(g *Grant) bool {
	return g.Kind != tunnel || slices.ContainsFunc(a.ports, func(p Port) bool { return p.Number == g.Port })
}

func (a *Agent) tunnels() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, x := range a.accesses {
		if x.grant.Kind == tunnel && x.ctx.Err() == nil {
			return true
		}
	}
	return false
}

// assign takes over what the controller wants. Only a valid signature gives
// access, but anything the controller says can take it away.
func (a *Agent) assign(ctx context.Context, list []assignment) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	for _, x := range a.accesses {
		x.assigned = false
	}
	for _, in := range list {
		g, err := verify(in.Token, a.Resource, a.GrantKey, now)
		if err != nil {
			continue
		}
		x := a.accesses[g.ID]
		if x == nil {
			if len(a.accesses) >= maxAccesses {
				continue
			}
			x = &access{grant: g}
			x.ctx, x.cancel = context.WithDeadline(ctx, g.ExpiresAt)
			a.accesses[g.ID] = x
			if in.Revoke || !g.live(now) {
				x.cancel()
			} else if x.key, err = g.key(); err != nil {
				x.problem = err.Error()
				x.cancel()
			} else if !a.offers(&g) {
				x.problem = errPort.Error()
				x.cancel()
			} else {
				a.Audit(fmt.Sprintf("%s has access to %s until %s UTC, grant %s", person(&g), g.target(), g.ExpiresAt.UTC().Format("15:04"), g.ID))
			}
		}
		x.assigned = true
		if x.ctx.Err() == nil && (in.Revoke || !g.live(now) || !g.same(&x.grant)) {
			x.cancel()
			a.Audit(fmt.Sprintf("%s has no access any more, grant %s", person(&x.grant), g.ID))
		}
	}
	for id, x := range a.accesses {
		if x.assigned {
			continue
		}
		x.cancel()
		// Until then a copy of the token could still pass for a new one.
		if x.sessions == 0 && now.After(x.grant.ExpiresAt.Add(maxGrant)) {
			delete(a.accesses, id)
		}
	}
}

// connect goes to meet a client that waits at the controller.
func (a *Agent) connect(c connection) {
	a.mu.Lock()
	defer a.mu.Unlock()
	x := a.accesses[c.GrantID]
	if x == nil || x.ctx.Err() != nil || !x.assigned || !hexadecimal(c.ID, 32) {
		return
	}
	shell, protocol, most := x.grant.Kind != tunnel, "", maxSessions
	if !shell {
		protocol, most = "tcp", maxTunnels
	}
	same := 0
	for _, s := range a.sessions {
		if s == shell {
			same++
		}
	}
	if _, known := a.sessions[c.ID]; known || c.Protocol != protocol || same >= most {
		return
	}
	a.sessions[c.ID] = shell
	x.sessions++
	a.active.Go(func() {
		defer func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			delete(a.sessions, c.ID)
			x.sessions--
		}()
		var local net.Conn
		if !shell {
			ctx, cancel := context.WithTimeout(x.ctx, requestTimeout)
			defer cancel()
			var err error
			if local, err = a.Open(ctx, x.grant.Port); err != nil {
				return // nothing listens there, so the client gets no answer
			}
			defer local.Close()
		}
		ws, _, err := websocket.Dial(x.ctx, "wss://"+strings.TrimPrefix(a.URL, "https://")+"/agent/attach/"+c.ID, &websocket.DialOptions{HTTPClient: a.client})
		if err != nil {
			return // the client gave up, or tries again
		}
		defer ws.CloseNow()
		remote := websocket.NetConn(x.ctx, ws, websocket.MessageBinary)
		if !shell {
			a.mu.Lock()
			first := !x.used
			x.used = true
			a.mu.Unlock()
			if first {
				a.Audit(fmt.Sprintf("%s uses %s, grant %s", person(&x.grant), x.grant.target(), c.GrantID))
			}
			relay(x.ctx, remote, local)
			return
		}
		a.Audit(fmt.Sprintf("%s connected, grant %s", person(&x.grant), c.GrantID))
		a.Serve(x.ctx, remote, a.host, x.grant.Username, x.key)
		a.Audit(fmt.Sprintf("%s disconnected, grant %s", person(&x.grant), c.GrantID))
	})
}

// relay copies in both directions until one of them ends, as the controller does
// too. What came before the end still arrives.
func relay(ctx context.Context, remote, local net.Conn) {
	stop := context.AfterFunc(ctx, func() { local.Close() })
	defer stop()
	done := make(chan struct{}, 2)
	copying := func(to, from net.Conn) { io.Copy(to, from); done <- struct{}{} }
	go copying(local, remote)
	go copying(remote, local)
	<-done
	remote.Close()
	local.Close()
	<-done
}

func (g *Grant) target() string {
	if g.Kind == tunnel {
		return fmt.Sprint("TCP port ", g.Port)
	}
	return "a root shell"
}

// person names the owner of a grant in the log, quoted because it is only text
// from the identity provider.
func person(g *Grant) string {
	for _, name := range []string{g.OwnerEmail, g.OwnerName, g.Owner} {
		if name != "" {
			return fmt.Sprintf("%+q", name[:min(len(name), 120)])
		}
	}
	return "Somebody"
}
