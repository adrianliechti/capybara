//go:build integration

package test

import (
	"bufio"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Forward only on host loopback. The kernel still sees a normal LAN TCP
// connection through its USB Ethernet or GEM driver.
func TestPiRemote(t *testing.T) {
	if board := os.Getenv("PI_BOARD"); board != "xhci" && board != "gem" && board != "pi5" {
		t.Skip("requires a Pi network test machine")
	}
	port, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := port.Addr().String()
	port.Close()
	forward := ",hostfwd=tcp:" + addr + "-:2323"
	opts := []string{"-netdev", "user,id=eth,ipv6=off" + forward, "-device", "usb-net,netdev=eth"}
	switch os.Getenv("PI_BOARD") {
	case "gem":
		opts = []string{"-nic", "user,model=cadence_gem,ipv6=off" + forward}
	case "pi5":
		opts = []string{"-nic", "user,ipv6=off" + forward}
	}
	local, status := bootPi(t, opts...)
	if os.Getenv("PI_USB_TEST") == "1" {
		if !strings.Contains(status, "USB test image") {
			t.Fatal(status)
		}
	} else {
		local.expect("remote", "Remote off. Type remote on to enable.\n")
		local.send("remote on")
		status = local.until(prompt)
	}
	_, rest, ok := strings.Cut(status, "nc 10.0.2.15 2323\nCode: ")
	code, _, _ := strings.Cut(rest, "\n")
	if !ok || len(code) != 6 {
		t.Fatal(status)
	}

	dial := func() *machine {
		t.Helper()
		conn, err := net.DialTimeout("tcp4", addr, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(20 * time.Second))
		m := &machine{t: t, in: conn, out: bufio.NewReader(conn)}
		if got := m.until("Code: "); got != "Capybara OS (plain TCP)\nCode: " {
			t.Fatal(got)
		}
		return m
	}
	closed := func(m *machine, want string) {
		t.Helper()
		got, err := io.ReadAll(m.out)
		if err != nil || string(got) != want {
			t.Fatalf("on disconnect got %q, %v, want %q", got, err, want)
		}
		m.in.Close()
	}

	client := dial()
	client.send("000000\nwrite bad wrong-code")
	closed(client, "Wrong code.\n")
	local.expect("ls", "(empty)\n")

	client = dial()
	client.send(code + "\r\nwrite note hello\r\ncat note\r")
	for _, want := range []string{prompt, prompt, "hello\n" + prompt} {
		if got := client.until(prompt); got != want {
			t.Fatalf("login and pipelined CRLF commands: %q, want %q", got, want)
		}
	}
	local.expect("cat note", "hello\n")
	client.send("usb")
	if got := client.until(prompt); !strings.Contains(got, "no keyboard detected") {
		t.Fatalf("missing remote USB status: %q", got)
	}
	// Both consoles use the same volume but keep independent input lines.
	io.WriteString(local.in, "write local par")
	client.send("append note  Pi\nnet\nping gateway\nremote off")
	for _, want := range []string{prompt, "10.0.2.15  (DHCP)", "reply from 10.0.2.2", "unavailable on this console"} {
		if got := client.until(prompt); !strings.Contains(got, want) {
			t.Fatalf("remote output %q, want %q", got, want)
		}
	}
	local.send("tial")
	if got := local.until(prompt); got != "write local partial\n"+prompt {
		t.Fatal(got)
	}
	local.expect("cat note", "hello Pi\n")
	local.expect("cat local", "partial\n")

	// Cross both socket rings. A full-size cat must drain before the next
	// command runs, without truncation or accidentally duplicating input.
	data := strings.Repeat("0123456789abcdef", fs.MaxSize/16)
	var batch strings.Builder
	count := 0
	for i := 0; i < len(data); i += 1000 {
		batch.WriteString("append big " + data[i:min(i+1000, len(data))] + "\n")
		count++
	}
	client.send(batch.String() + "cat big\nexit\nrm big")
	for range count {
		if got := client.until(prompt); got != prompt {
			t.Fatal(got)
		}
	}
	if got := client.until(prompt); got != data+"\n"+prompt {
		t.Fatalf("bad full-size cat response (%d bytes)", len(got))
	}
	closed(client, "Bye.\n")

	client = dial()
	client.send(code + "\nls")
	client.until(prompt)
	if got := client.until(prompt); !strings.Contains(got, "65536  big\n") {
		t.Fatal(got)
	}
	local.expect("remote off", "Remote off. Type remote on to enable.\n")
	closed(client, "")
	local.expect("cat note", "hello Pi\n")
}
