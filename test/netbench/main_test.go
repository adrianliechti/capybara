package main

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestTransfers(t *testing.T) {
	ip := net.IPv4(127, 0, 0, 1)
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	server := endpoint{listener: ln, peer: ip}
	for value, count := range map[string]int{"": 4, "16": 16} {
		t.Setenv("NET_STREAMS", value)
		t.Setenv("NET_PINGS", value)
		done := make(chan error, 1)
		go func() { done <- server.benchmark(1, count) }()
		if err := run([]string{"connect", ln.Addr().String(), "1"}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestRejectBadData(t *testing.T) {
	for _, test := range []struct {
		name    string
		message []byte
		want    string
	}{
		{"wrong size", []byte{0, 4, 0, 2}, "settings disagree"},
		{"wrong stream", []byte{4, 4, 0, 1}, "settings disagree"},
		{"truncated", []byte{0, 4, 0, 1, 42}, "unexpected EOF"},
		{"corrupt", append([]byte{0, 4, 0, 1}, make([]byte, block)...), "block 0 changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			a.SetDeadline(time.Now().Add(2 * time.Second))
			go func() { defer b.Close(); b.Write(test.message) }()
			id, err := identify(a, true, 0, 4, 1)
			if err == nil {
				err = transfer(a, id, false, 1)
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("got %v, want %q", err, test.want)
			}
		})
	}
}

func TestLatencyMismatch(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	a.SetDeadline(time.Now().Add(2 * time.Second))
	go func() { defer b.Close(); b.Write([]byte("wrong-id")) }()
	if err := echo(a, false, make([]byte, 8), make([]byte, 8)); err == nil || !strings.Contains(err.Error(), "probe changed") {
		t.Fatal("unexpected probe result", err)
	}
	for _, s := range []string{"-1", "1001", "many"} {
		t.Setenv("NET_PINGS", s)
		if err := new(endpoint).benchmark(1, 4); err == nil || !strings.Contains(err.Error(), "NET_PINGS") {
			t.Fatal("accepted invalid count", s)
		}
	}
}
