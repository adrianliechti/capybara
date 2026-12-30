package mole

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Grant is what this machine needs of a temporary access that the controller
// has signed. Everything else in it is for other kinds of agents.
type Grant struct {
	AgentID     string            `json:"agent_id"`
	ResourceKey string            `json:"resource_key"`
	Scope       map[string]string `json:"scope"`
	Kind        string            `json:"kind"`
	Port        int               `json:"port"`
	ID          string            `json:"id"`
	ResourceID  string            `json:"resource_id"`
	Owner       string            `json:"owner"`
	OwnerName   string            `json:"owner_name"`
	OwnerEmail  string            `json:"owner_email"`
	Profile     string            `json:"profile"`
	Username    string            `json:"username"`
	PublicKey   string            `json:"public_key"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	RevokedAt   *time.Time        `json:"revoked_at"`
	Approved    bool              `json:"approved"`
}

const (
	kind     = "linux" // the controller has no kind of its own for Capybara
	profile  = "administrator"
	tunnel   = "tcp" // the kind of a grant for one port
	connect  = "connect"
	maxGrant = time.Hour
	maxSkew  = 30 * time.Second
)

var errGrant = errors.New("invalid grant")

// audience is one name or a list of them, as in RFC 7519.
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = audience{one}
		return nil
	}
	return json.Unmarshal(b, (*[]string)(a))
}

// verify checks the signature of a grant and that it is for this machine. It
// says nothing about whether the grant is still live, or offered here.
func verify(token, resource string, key ed25519.PublicKey, now time.Time) (Grant, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || len(key) != ed25519.PublicKeySize {
		return Grant{}, errGrant
	}
	var raw [3][]byte
	for i, p := range parts {
		var err error
		if raw[i], err = base64.RawURLEncoding.DecodeString(p); err != nil {
			return Grant{}, errGrant
		}
	}
	var header struct {
		Algorithm string            `json:"alg"`
		Critical  []json.RawMessage `json:"crit"`
	}
	if json.Unmarshal(raw[0], &header) != nil || header.Algorithm != "EdDSA" || header.Critical != nil ||
		!ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), raw[2]) {
		return Grant{}, errGrant
	}
	var c struct {
		Grant    Grant    `json:"grant"`
		Issuer   string   `json:"iss"`
		Subject  string   `json:"sub"`
		Audience audience `json:"aud"`
		Expires  int64    `json:"exp"`
		ID       string   `json:"jti"`
	}
	if json.Unmarshal(raw[1], &c) != nil {
		return Grant{}, errGrant
	}
	g := c.Grant
	if c.Issuer != "mole" || len(c.Audience) != 1 || c.Audience[0] != resource || g.ResourceID != resource ||
		g.AgentID != "" || g.ResourceKey != "" || len(g.Scope) != 0 ||
		!hexadecimal(g.ID, 32) || c.ID != g.ID || c.Subject != g.Owner || c.Expires != g.ExpiresAt.Unix() ||
		g.ExpiresAt.Before(g.CreatedAt) || g.ExpiresAt.Sub(g.CreatedAt) > maxGrant || g.CreatedAt.After(now.Add(maxSkew)) {
		return Grant{}, errGrant
	}
	return g, nil
}

func (g *Grant) live(now time.Time) bool {
	return g.Approved && g.RevokedAt == nil && now.Before(g.ExpiresAt)
}

// key returns the one SSH key that may use the grant, or why there is none. One
// for a port needs none here.
// Capybara has no other accounts, so a shell here is always root's. Never pass
// that off as the standard profile.
func (g *Grant) key() (ssh.PublicKey, error) {
	if g.Kind == tunnel && g.Profile == connect && g.Username == "" && g.Port > 0 && g.Port <= 65535 {
		return nil, nil // the controller checks the client's key
	}
	if g.Kind != kind || g.Profile != profile || g.Port != 0 || g.Username != "m_"+g.ID[:16] {
		return nil, errors.New("Capybara offers only a root shell and TCP ports")
	}
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(g.PublicKey))
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 || key.Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("the grant has no valid SSH key")
	}
	return key, nil
}

// same tells whether the controller sent a grant again, unchanged in
// everything that decides who may do what and until when.
func (g *Grant) same(o *Grant) bool {
	return g.Kind == o.Kind && g.Port == o.Port && g.Owner == o.Owner && g.Profile == o.Profile &&
		g.Username == o.Username && g.PublicKey == o.PublicKey && g.ExpiresAt.Equal(o.ExpiresAt)
}

func hexadecimal(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
}
