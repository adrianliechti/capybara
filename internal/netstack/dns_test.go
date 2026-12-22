package netstack

import (
	"bytes"
	"strings"
	"testing"
)

func TestDNS(t *testing.T) {
	b := bytes.Repeat([]byte{0xaa}, 512)
	n := DNSQuery(b, []byte("www.Example.test."), 0x5291)
	if n != 34 || string(b[12:n-4]) != "\x03www\x07Example\x04test\x00" {
		t.Fatalf("bad question %x", b[:n])
	}
	query := b[:n]
	response := bytes.Clone(query)
	put16(response[2:], 0x8180)
	put16(response[6:], 2)
	// Alias to app.Example.test, then a compressed A record.
	response = append(response, 0xc0, 12, 0, 5, 0, 1, 0, 0, 1, 0, 0, 6, 3, 'a', 'p', 'p', 0xc0, 16)
	response = append(response, 0xc0, byte(n+12), 0, 1, 0, 1, 0, 0, 1, 0, 0, 4, 192, 0, 2, 10)
	if ip := DNSAnswer(query, response); ip != 0xc000020a {
		t.Fatalf("bad answer %x", ip)
	}
	for i := range response {
		if DNSAnswer(query, response[:i]) != 0 {
			t.Fatal("accepted a truncated answer")
		}
	}
	for _, at := range []int{0, 2, 3, 13, 35, n + 13, len(response) - 1 - 14} {
		bad := bytes.Clone(response)
		bad[at] ^= 2
		if at == n+13 {
			bad[n+12], bad[n+13] = 0xc0, byte(n+12)
		}
		if DNSAnswer(query, bad) != 0 {
			t.Errorf("accepted bad response at %d", at)
		}
	}
	for _, name := range []string{"", ".", "bad..name", ".example", "bad host", strings.Repeat("x", 64)} {
		if DNSQuery(b, []byte(name), 0) != 0 {
			t.Errorf("accepted %q", name)
		}
	}
}

func TestDottedDecimal(t *testing.T) {
	if ParseIP([]byte("192.168.1.254")) != 0xc0a801fe {
		t.Fatal("bad IPv4 address")
	}
	for _, arg := range []string{"192.168.300.1", "10.0..1", "10.0.0.", "1.2.3.4.5", "localhost", "224.0.0.1", "0.0.0.0"} {
		if ParseIP([]byte(arg)) != 0 {
			t.Errorf("accepted %q", arg)
		}
	}
}
