package wifi

import (
	"encoding/hex"
	"strings"
	"testing"
)

func TestProfile(t *testing.T) {
	key, _ := NewKey([]byte("test password"), []byte("Home"))
	p, ok := ParseProfile([]byte("486f6d65 " + hex.EncodeToString(key[:])))
	if !ok || p.open || string(p.Name()) != "Home" || p.key != key {
		t.Fatal("cannot reload a saved network")
	}
	for _, line := range []string{"", " open", "41", "4 open", "zz open", "41 open extra", "41 00", strings.Repeat("41", MaxName+1) + " open"} {
		if bad, ok := ParseProfile([]byte(line)); ok || bad != (Profile{}) {
			t.Errorf("accepted %q", line)
		}
	}
}

func TestPrintName(t *testing.T) {
	var s strings.Builder
	PrintName([]byte("Café\n\x1b[2J\x9b\u009b\u2028\xff"), func(b byte) { s.WriteByte(b) })
	if got := s.String(); got != "Café..[2J...." {
		t.Fatalf("got %q", got)
	}
}

func TestScanAndJoin(t *testing.T) {
	a := newAccessPoint(t, "Home", "")
	p, ok := ParseProfile([]byte("486f6d65 open"))
	if !ok || !p.open {
		t.Fatal("cannot reload an open network")
	}
	// A saved network and the initial scan can be requested together.
	a.s.Configure(p, true, 0)
	for i := uint32(0); i < 3000; i += 100 {
		a.s.Configure(p, false, i)
		a.run(i, i+100)
	}
	if a.s.State != Up {
		t.Fatal(a.s.State, a.s.Failure)
	}
	// A cable takes precedence. A standalone scan must not rejoin.
	a.s.Configure(Profile{}, true, 3000)
	a.run(3000, 6000)
	if a.s.State != Idle || a.s.Count != 1 {
		t.Fatalf("state %d, networks %d", a.s.State, a.s.Count)
	}
	a.s.Configure(p, false, 6000)
	a.run(6000, 9000)
	if a.s.State != Up {
		t.Fatal(a.s.State, a.s.Failure)
	}
	// An explicit retry must not report a previous failure to the prompt.
	a.s.fail("no answer", 9000)
	a.s.Configure(p, true, 9001)
	if a.s.State != Scanning || a.s.Failure != "" {
		t.Fatal(a.s.State, a.s.Failure)
	}
}
