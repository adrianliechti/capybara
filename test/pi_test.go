//go:build integration

package test

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The Pi kernels poll forever. boot's cleanup stops QEMU after each case.
func bootPi(t *testing.T, opts ...string) (*machine, string) {
	t.Helper()
	var board string
	switch os.Getenv("PI_BOARD") {
	case "":
		t.Skip("run with make test-pi5-shell")
	case "raspi3b":
		board = "QEMU raspi3b  /  ARM64"
	case "xhci":
		board = "QEMU virt  /  xHCI"
	case "gem":
		board = "QEMU ZynqMP  /  GEM"
	case "pi5":
		board = "Raspberry Pi 5  /  ARM64"
	default:
		t.Fatal("unexpected Pi test machine")
	}
	m := boot(t, opts...)
	banner := m.until(prompt)
	if !strings.Contains(banner, board) || !strings.Contains(banner, "PASS    WFS2") ||
		strings.Contains(banner, "HDMI unavailable") || strings.Contains(banner, "run.txt") {
		t.Fatalf("boot failed: %q", banner)
	}
	return m, banner
}

func TestPiBoot(t *testing.T) {
	var opts []string
	switch os.Getenv("PI_BOARD") {
	case "gem":
		opts = []string{"-nic", "user,model=cadence_gem,ipv6=off"}
	case "pi5":
		opts = []string{"-nic", "user,ipv6=off"}
	}
	m, banner := bootPi(t, opts...)
	if !strings.Contains(banner, "no keyboard detected") {
		t.Fatal(banner)
	}
	m.expect("ls", "(empty)\n")
	m.expect("write note Hello", "")
	m.expect("append note  Pi!", "")
	m.expect("cat note", "Hello Pi!\n")
	m.expect("mv note message", "")
	m.expect("ls", "9  message\n")
	m.expect("rm message", "")
	m.expect("df", "WFS2  0/4096 files, 0 bytes used, 6136 KiB free\n")
	m.expect("roomette", "unavailable on this board\n")
	m.expect("clear", "\x1b[2J\x1b[H")
	m.expect("ls", "(empty)\n")
	if len(opts) != 0 {
		checkPiNetwork(t, m)
	} else {
		m.expect("net", "Ethernet unavailable\n")
	}
}

// controlSocket is where QEMU listens for commands. Its path has to be short.
func controlSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "qmp")
}

// control returns a function that has QEMU execute a command.
func control(t *testing.T, path string) func(name string, args map[string]any) {
	t.Helper()
	command := query(t, path)
	return func(name string, args map[string]any) { t.Helper(); command(name, args) }
}

// query is the same for a command whose result matters.
func query(t *testing.T, path string) func(name string, args map[string]any) json.RawMessage {
	t.Helper()
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	for i := 0; err != nil && i < 100; i++ { // QEMU may have just started
		time.Sleep(50 * time.Millisecond)
		conn, err = net.DialTimeout("unix", path, 2*time.Second)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	limit := func() { conn.SetDeadline(time.Now().Add(60 * time.Second)) } // for each command
	limit()
	in, out := json.NewDecoder(conn), json.NewEncoder(conn)
	var hello json.RawMessage
	if err := in.Decode(&hello); err != nil {
		t.Fatal(err)
	}
	command := func(name string, args map[string]any) json.RawMessage {
		t.Helper()
		limit()
		if err := out.Encode(map[string]any{"execute": name, "arguments": args}); err != nil {
			t.Fatal(err)
		}
		for {
			var result map[string]json.RawMessage
			if err := in.Decode(&result); err != nil {
				t.Fatal(err)
			}
			if result["error"] != nil {
				t.Fatalf("%s: %s", name, result["error"])
			}
			if result["return"] != nil {
				return result["return"]
			}
		}
	}
	command("qmp_capabilities", map[string]any{})
	return command
}

func TestPiUSB(t *testing.T) {
	// The Pi 5 has two controllers. Its devices need the name of a bus.
	var bus string
	network := []string{"-netdev", "user,id=eth,net=10.0.2.0/24,host=10.0.2.2,dns=10.0.2.3,ipv6=off", "-device", "usb-net,port=1.2,netdev=eth"}
	switch os.Getenv("PI_BOARD") {
	case "xhci":
		bus = "xhci.0"
	case "pi5":
		bus = "usb-bus.0"
		network = []string{"-nic", "user,ipv6=off"}
	default:
		t.Skip("requires the USB test machine")
	}
	path := controlSocket(t)
	m, banner := bootPi(t, append([]string{"-device", "usb-hub,bus=" + bus, "-device", "usb-kbd,id=keys,port=1.1,bus=" + bus,
		"-qmp", "unix:" + path + ",server=on,wait=off"}, network...)...)
	if !strings.Contains(banner, "keyboard detected (US)") || !strings.Contains(banner, "Ethernet") || strings.Contains(banner, "errors") {
		t.Fatal(banner)
	}

	// Inject HID key presses through QEMU. No bytes are sent to the serial
	// port until after we have verified the result of the USB command.
	command := control(t, path)
	typeLS := func() {
		t.Helper()
		for _, key := range []string{"l", "s", "ret"} {
			command("send-key", map[string]any{"keys": []map[string]string{{"type": "qcode", "data": key}}, "hold-time": 30})
			time.Sleep(60 * time.Millisecond)
		}
		if got := m.until(prompt); got != "ls\n(empty)\n"+prompt {
			t.Fatal(got)
		}
	}
	typeLS()
	m.send("usb")
	if got := m.until(prompt); !strings.Contains(got, "8-byte boot") || !strings.Contains(got, "presses 3\n") ||
		!strings.Contains(got, "last size 8  short 0  errors 0") || !strings.Contains(got, "keys down 0") {
		t.Fatalf("keyboard status: %s", got)
	}
	command("device_del", map[string]any{"id": "keys"})
	if got := m.until(prompt); !strings.Contains(got, "USB keyboard disconnected") {
		t.Fatal(got)
	}
	command("device_add", map[string]any{"driver": "usb-kbd", "id": "keys2", "bus": bus, "port": "1.1", "usb_version": 1})
	if got := m.until(prompt); !strings.Contains(got, "USB keyboard detected") {
		t.Fatal(got)
	}
	typeLS()
	checkPiNetwork(t, m)
	m.expect("write test serial still works", "")
	m.expect("cat test", "serial still works\n")
}

func checkPiNetwork(t *testing.T, m *machine) {
	t.Helper()
	m.send("net")
	if got := m.until(prompt); !strings.Contains(got, "10.0.2.15  (DHCP)") || !strings.Contains(got, "gateway 10.0.2.2  DNS 10.0.2.3") {
		t.Fatal(got)
	}
	count := 1
	switch os.Getenv("PI_BOARD") {
	case "xhci":
		count = 130 // wrap the event ring and both endpoint rings
	case "gem", "pi5":
		count = 33 // wrap both descriptor rings
	}
	for i := 0; i < count; i++ {
		m.send("ping gateway")
		if got := m.until(prompt); !strings.Contains(got, "reply from 10.0.2.2") {
			t.Fatalf("ping %d: %s", i+1, got)
		}
	}
}
