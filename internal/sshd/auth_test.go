package sshd

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestAuthorized(t *testing.T) {
	key := func() ssh.PublicKey {
		k, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		pub, err := ssh.NewPublicKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pub
	}
	pub, other := key(), key()
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	for _, prefix := range []string{"# ", "restrict ", "no-pty ", "command=\"ls /mnt\" ", "from=\"192.0.2.1\" ", "cert-authority ", "no-agent-forwarding,no-port-forwarding "} {
		if authorized([]byte(prefix+line), pub) {
			t.Errorf("ignored restriction %q", prefix)
		}
	}
	data := []byte("bad data\r\n# old line\n   " + line + " office computer\r\n")
	if !authorized(data, pub) || authorized(data, other) || authorized(nil, pub) || authorized(data, &ssh.Certificate{Key: pub}) {
		t.Fatal("expected only the listed plain key to match")
	}
}

func TestPasswordLimit(t *testing.T) {
	var g guesses
	ip := netip.MustParseAddr("192.0.2.17")
	now := time.Unix(1, 0)
	tries := 0
	wrong := func() bool { tries++; return false }
	right := func() bool { return true }
	for range freeGuesses + 1 {
		if g.allow(ip, now, wrong) {
			t.Fatal("accepted a wrong password")
		}
	}
	if tries != freeGuesses || g.allow(ip, now, right) || g.allow(netip.MustParseAddr("::ffff:192.0.2.17"), now, right) {
		t.Fatal("did not throttle repeated guesses", tries)
	}
	if !g.allow(ip.Next(), now, right) || !g.allow(ip, now.Add(guessPause), right) {
		t.Fatal("blocked a different client or a later retry")
	}
	g.forget(now.Add(time.Hour))
	if len(g.wrong) != 0 {
		t.Fatal("kept expired addresses")
	}
}
