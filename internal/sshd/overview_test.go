package sshd

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/console"
)

func TestOverview(t *testing.T) {
	o := Overview{Name: "Raspberry Pi 5", Arch: "arm64", Build: "test\x1b[31m", GiB: 16, MHz: 2400}
	o.Network.Address = 0xac10140c
	for _, w := range []window{{}, {Columns: 80, Rows: 24}, {Columns: 133, Rows: 40}, {Columns: 42, Rows: 15}} {
		screen := o.draw(w, false)
		for _, label := range []string{"Capybara OS", "Raspberry Pi 5", "16 GiB memory", "2400 MHz", "ssh root@172.16.20.12", "F2  Recovery", "Ctrl-D  Logout", "root@capybara:/# "} {
			if !strings.Contains(screen, label) {
				t.Fatalf("missing %q at %+v: %q", label, w, screen)
			}
		}
		if strings.Contains(screen, "\x1b[31m") {
			t.Fatal("unescaped build name")
		}
		if line := o.draw(w, true); strings.Contains(line, "Recovery") || !strings.Contains(line, "Capybara OS") {
			t.Fatal(line)
		}
	}
}

func TestOverviewInput(t *testing.T) {
	for _, tc := range []struct {
		in       []string
		recovery bool
		rest     string
	}{
		{[]string{"\x1b", "O", "Qls\r"}, true, "ls\r"},
		{[]string{"\x1b[1", "2~"}, true, ""},
		{[]string{"\x1b[[B"}, true, ""},
		{[]string{"\x1d"}, true, ""},
		{[]string{"\x1b[A"}, false, "\x1b[A"},
		{[]string{"\r"}, false, ""},
		{[]string{"timmy help\r"}, false, "timmy help\r"},
	} {
		packets := make(chan console.Packet, len(tc.in))
		for _, part := range tc.in {
			packets <- console.Packet{Data: []byte(part)}
		}
		close(packets)
		keys := console.Keyboard{Typed: packets}
		recovery, err := (Overview{}).choose(t.Context(), io.Discard, &keys, &window{}, nil)
		if err != nil || recovery != tc.recovery || string(keys.Rest) != tc.rest {
			t.Fatalf("keys %q: %v, %q, %v", tc.in, recovery, keys.Rest, err)
		}
	}
	for _, source := range []string{"", "\x04"} {
		keys := console.NewKeyboard(t.Context(), strings.NewReader(source))
		if _, err := (Overview{}).choose(t.Context(), io.Discard, keys, &window{}, nil); !errors.Is(err, io.EOF) {
			t.Fatalf("expected logout, got %v", err)
		}
	}
}
