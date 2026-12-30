// Package moletest is a small Mole controller for tests. It has the part of the
// protocol that agents see, written down apart from the code that it tests.
package moletest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
)

type Grant struct {
	Claims map[string]any // of the grant itself
	Signer ssh.Signer
	Revoke bool
	State  string // that the agent has reported
	Error  string
}

func (g *Grant) ID() string { return g.Claims["id"].(string) }

type Controller struct {
	URL      string // as the agent reaches it
	CA       []byte // PEM
	Token    string
	Resource string
	Kind     string
	Lifetime time.Duration // of the certificates for machines
	Sign     ed25519.PrivateKey

	mu         sync.Mutex
	ca         *x509.Certificate
	caKey      ed25519.PrivateKey
	grants     map[string]*Grant
	waiting    map[string]*relay
	beat       map[string]any
	facts      any
	rotations  int
	unenrolled bool
	server     *http.Server
}

type relay struct {
	grant    string
	protocol string
	agent    chan net.Conn
	done     chan struct{}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ID is a random one.
func ID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func key() ed25519.PrivateKey {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	return must(k, err)
}

// Start listens on this computer. Host is how the agent calls it.
func Start(host string) *Controller {
	ln := must(net.Listen("tcp4", "127.0.0.1:0"))
	c := &Controller{
		URL:   fmt.Sprintf("https://%s:%d", host, ln.Addr().(*net.TCPAddr).Port),
		Token: ID() + ID(), Resource: ID(), Kind: "linux", Lifetime: 24 * time.Hour, Sign: key(), caKey: key(),
		grants: map[string]*Grant{}, waiting: map[string]*relay{},
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(240 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der := must(x509.CreateCertificate(rand.Reader, ca, ca, c.caKey.Public(), c.caKey))
	c.ca = must(x509.ParseCertificate(der))
	c.CA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	leaf := key()
	server := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		server.IPAddresses = []net.IP{ip}
	} else {
		server.DNSNames = []string{host}
	}
	der = must(x509.CreateCertificate(rand.Reader, server, c.ca, leaf.Public(), c.caKey))
	m := http.NewServeMux()
	m.HandleFunc("POST /agent/enroll", c.enroll)
	m.HandleFunc("POST /api/enroll", c.enroll)
	m.HandleFunc("POST /agent/sync", c.sync)
	m.HandleFunc("POST /agent/rotate", c.rotate)
	m.HandleFunc("GET /agent/attach/{id}", c.attach)
	c.server = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The console enrolls too, but does nothing else for agents.
		if agent := r.TLS.NegotiatedProtocol != ""; agent != strings.HasPrefix(r.URL.Path, "/agent/") {
			http.Error(w, "protocol", 400)
			return
		}
		m.ServeHTTP(w, r)
	}), TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}, ClientAuth: tls.RequestClientCert,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: leaf}},
	}}
	// A proxy finds the agents by this mark, also for a WebSocket. Others see
	// the same certificate, but reach the console.
	others := c.server.TLSConfig.Clone()
	others.NextProtos = nil
	c.server.TLSConfig.GetConfigForClient = func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		if len(h.SupportedProtos) == 0 || h.SupportedProtos[0] != "mole-agent" {
			return others, nil
		}
		return nil, nil
	}
	go c.server.ServeTLS(ln, "", "")
	return c
}

func (c *Controller) Close() { c.server.Close() }

func (c *Controller) issue(text string) (string, error) {
	p, _ := pem.Decode([]byte(text))
	if p == nil {
		return "", fmt.Errorf("no request")
	}
	csr, err := x509.ParseCertificateRequest(p.Bytes)
	if err != nil {
		return "", err
	}
	if err := csr.CheckSignature(); err != nil {
		return "", err
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: c.Resource},
		NotBefore: time.Now().Add(-9 * 24 * time.Hour), NotAfter: time.Now().Add(c.Lifetime), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, c.ca, csr.PublicKey, c.caKey)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), err
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (c *Controller) enroll(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var in struct{ Token, CSR string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || c.Token == "" || in.Token != c.Token {
		http.Error(w, "token", 401)
		return
	}
	cert, err := c.issue(in.CSR)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	c.Token = ""
	reply(w, map[string]any{"kind": c.Kind, "resource_id": c.Resource, "certificate": cert, "ca": string(c.CA),
		"grant_key": base64.StdEncoding.EncodeToString(c.Sign.Public().(ed25519.PublicKey)), "agent_url": c.URL})
}

// machine checks the certificate as of now, minus some time for a renewal.
func (c *Controller) machine(w http.ResponseWriter, r *http.Request, grace time.Duration) bool {
	if len(r.TLS.PeerCertificates) == 1 {
		p := r.TLS.PeerCertificates[0]
		if p.CheckSignatureFrom(c.ca) == nil && p.Subject.CommonName == c.Resource && time.Now().Before(p.NotAfter.Add(grace)) {
			return true
		}
	}
	http.Error(w, "machine", 401)
	return false
}

func (c *Controller) rotate(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.machine(w, r, 7*24*time.Hour) {
		return
	}
	var in struct{ CSR string }
	json.NewDecoder(r.Body).Decode(&in)
	c.Lifetime = 24 * time.Hour
	cert, err := c.issue(in.CSR)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	c.rotations++
	reply(w, map[string]string{"certificate": cert})
}

func (c *Controller) sync(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.machine(w, r, 0) {
		return
	}
	beat := map[string]any{}
	if err := json.NewDecoder(r.Body).Decode(&beat); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	c.beat = beat
	if f := beat["facts"]; f != nil {
		c.facts = f
	}
	for _, v := range beat["reports"].([]any) {
		v := v.(map[string]any)
		if g := c.grants[v["grant_id"].(string)]; g != nil {
			g.State = v["state"].(string)
			g.Error, _ = v["error"].(string)
		}
	}
	busy := false
	assigned, connections := []any{}, []any{}
	for _, g := range c.grants {
		if g.State != "cleaned" {
			busy = true
			assigned = append(assigned, map[string]any{"token": c.Seal(g.Claims), "revoke": g.Revoke || c.unenrolled})
		}
	}
	for id, x := range c.waiting {
		connections = append(connections, map[string]any{"id": id, "grant_id": x.grant, "protocol": x.protocol, "deadline": time.Now().Add(time.Hour)})
	}
	reply(w, map[string]any{"unenrolled": c.unenrolled && !busy, "assignments": assigned, "connections": connections})
}

func (c *Controller) attach(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	ok := c.machine(w, r, 0)
	x := c.waiting[r.PathValue("id")]
	delete(c.waiting, r.PathValue("id"))
	c.mu.Unlock()
	if !ok {
		return
	}
	if x == nil {
		http.Error(w, "connection", 404)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer ws.CloseNow()
	x.agent <- websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	<-x.done
}

// Seal signs a grant like the controller does.
func (c *Controller) Seal(g map[string]any) string {
	return Token(c.Sign, map[string]any{"alg": "EdDSA", "typ": "JWT"}, map[string]any{"grant": g, "iss": "mole", "sub": g["owner"],
		"aud": []string{c.Resource}, "exp": must(time.Parse(time.RFC3339Nano, g["expires_at"].(string))).Unix(), "jti": g["id"]})
}

func Token(key ed25519.PrivateKey, header, claims map[string]any) string {
	part := func(v any) string { return base64.RawURLEncoding.EncodeToString(must(json.Marshal(v))) }
	text := part(header) + "." + part(claims)
	return text + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(text)))
}

// NewGrant makes an approved one, which Add gives to the agent.
func (c *Controller) NewGrant(life time.Duration) *Grant {
	id, now := ID(), time.Now().UTC()
	signer := must(ssh.NewSignerFromKey(key()))
	return &Grant{Signer: signer, Claims: map[string]any{
		"id": id, "kind": "linux", "service_id": "administrator", "resource_id": c.Resource, "owner": "https://id.example|1", "owner_name": "Ada", "owner_email": "ada@example.com",
		"profile": "administrator", "reason": "testing", "username": "m_" + id[:16], "public_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
		"created_at": now.Format(time.RFC3339Nano), "expires_at": now.Add(life).Format(time.RFC3339Nano), "approved": true, "state": "provisioning",
	}}
}

// NewTunnel makes a grant for a port.
func (c *Controller) NewTunnel(port int, life time.Duration) *Grant {
	g := c.NewGrant(life)
	g.Claims["kind"], g.Claims["profile"], g.Claims["port"], g.Claims["username"] = "tcp", "connect", port, ""
	g.Claims["service_id"] = fmt.Sprint("tcp:", port)
	return g
}

func (c *Controller) Add(g *Grant) *Grant {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants[g.ID()] = g
	return g
}

func (c *Controller) Revoke(g *Grant) {
	c.mu.Lock()
	defer c.mu.Unlock()
	g.Revoke = true
}

func (c *Controller) Unenroll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unenrolled = true
}

// State returns what the agent last said about a grant.
func (c *Controller) State(g *Grant) (state, problem string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return g.State, g.Error
}

// Beat returns the latest heartbeat, the latest facts and how often the
// certificate was renewed.
func (c *Controller) Beat() (map[string]any, any, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.beat, c.facts, c.rotations
}

// Connect asks the agent for a connection and waits for it.
func (c *Controller) Connect(g *Grant, patience time.Duration) (net.Conn, error) {
	protocol := ""
	if g.Claims["kind"] == "tcp" {
		protocol = "tcp"
	}
	x := &relay{g.ID(), protocol, make(chan net.Conn, 1), make(chan struct{})}
	id := ID()
	c.mu.Lock()
	c.waiting[id] = x
	c.mu.Unlock()
	select {
	case conn := <-x.agent:
		return &relayed{conn, x, sync.Once{}}, nil
	case <-time.After(patience):
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("the agent did not connect")
	}
}

type relayed struct {
	net.Conn
	relay *relay
	once  sync.Once
}

func (r *relayed) Close() error {
	r.once.Do(func() { close(r.relay.done) })
	return r.Conn.Close()
}

// SSH opens a session client for a grant, with the host key that the agent has
// told about. User and signer are those of the grant unless given.
func (c *Controller) SSH(g *Grant, user string, signer ssh.Signer, patience time.Duration) (*ssh.Client, error) {
	raw, err := c.Connect(g, patience)
	if err != nil {
		return nil, err
	}
	beat, _, _ := c.Beat()
	host, _, _, _, err := ssh.ParseAuthorizedKey([]byte(beat["host_key"].(string)))
	if err != nil {
		return nil, err
	}
	if user == "" {
		user = g.Claims["username"].(string)
	}
	if signer == nil {
		signer = g.Signer
	}
	conn, ch, reqs, err := ssh.NewClientConn(raw, "machine", &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.FixedHostKey(host)})
	if err != nil {
		raw.Close()
		return nil, err
	}
	return ssh.NewClient(conn, ch, reqs), nil
}
