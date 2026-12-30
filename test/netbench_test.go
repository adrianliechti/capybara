//go:build integration

package test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestNetworkThroughput times transfers, never boot or image import. Data
// integrity and completion are requirements. Throughput depends on the host.
func TestNetworkThroughput(t *testing.T) {
	program := os.Getenv("TEST_NETBENCH")
	if program == "" {
		t.Skip("run make bench-net or make bench-net-pair")
	}
	mib := os.Getenv("TEST_NET_MIB")
	size, err := strconv.Atoi(mib)
	if err != nil || size < 1 || size > 1024 {
		t.Fatal("NET_MIB must be between 1 and 1024")
	}
	streams := os.Getenv("NET_STREAMS")
	switch streams {
	case "2", "4", "8", "16":
	default:
		t.Fatal("NET_STREAMS must be 2, 4, 8 or 16")
	}
	pings := os.Getenv("NET_PINGS")
	if pings == "" {
		pings = "0"
	}
	samples, err := strconv.Atoi(pings)
	if err != nil || samples < 0 || samples > 1000 {
		t.Fatal("NET_PINGS must be 0 to 1000")
	}
	flags := os.Getenv("QEMUFLAGS")
	pair := os.Getenv("TEST_NET_PAIR") == "on"
	rate, err := strconv.Atoi(os.Getenv("TEST_NET_RATE"))
	if err != nil || rate < 0 || rate > 1000 || rate != 0 && !pair {
		t.Fatal("NET_RATE must be 0, or 1 to 1000 Mbit/s with bench-net-pair")
	}
	line := linkConfig(t, rate)
	if rate > 0 {
		// Four transfers in one direction at a time, then half the
		// payload in each direction at once. Even an ideal link needs
		// this much time before framing, boot or retransmissions.
		minimum := time.Duration(size) * (36 << 20) * time.Microsecond / time.Duration(rate)
		if timeout, err := time.ParseDuration(os.Getenv("TEST_TIMEOUT")); err == nil && minimum >= timeout {
			t.Fatalf("at %d Mbit/s the transfers alone need at least %s of the %s VM timeout, reduce NET_MIB", rate, minimum, timeout)
		}
	}
	port := 0
	const server, client = "192.0.2.10", "192.0.2.20"
	peer := "10.0.2.2"
	var socket string
	var attach func()
	if pair {
		peer = client
		// Keep the Unix socket path short on macOS.
		dir, err := os.MkdirTemp("", "capnet")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		socket = filepath.Join(dir, "link")
		if rate != 0 {
			attach = limitedLink(t, socket, line)
		}
	} else {
		port = freePort(t)
	}
	start := func(listen bool) *machine {
		t.Helper()
		settings := "guest=native image=probe cpus=2 memory=128 env=NET_STREAMS=" + streams
		if samples > 0 {
			settings += " env=NET_PINGS=" + pings
		}
		qemu := flags
		if pair {
			// No DHCP, NAT or external network on this point-to-point link.
			addr, mac, mode := client, "02", "off"
			if listen {
				addr, mac = server, "01"
				if attach == nil {
					mode = "on"
				}
			}
			settings += " network=own address=" + addr + "/24,192.0.2.1"
			fields := strings.Fields(flags)
			for i, f := range fields {
				if strings.HasPrefix(f, "user,id=net0,") {
					fields[i] = "stream,id=net0,addr.type=unix,addr.path=" + socket + ",server=" + mode
				}
				if strings.Contains(f, ",netdev=net0") {
					fields[i] += ",mac=52:54:00:12:34:" + mac
				}
			}
			qemu = strings.Join(fields, " ")
		} else {
			forward := fmt.Sprintf("ipv6=off,restrict=on,hostfwd=tcp:127.0.0.1:%d-:8182", port)
			qemu = strings.Replace(flags, "ipv6=off", forward, 1)
		}
		if listen {
			settings += " forward=8182:8182 arg=listen arg=0.0.0.0:8182 arg=" + peer
		} else {
			settings += " arg=connect arg=" + server + ":8182"
		}
		t.Setenv("QEMUFLAGS", qemu)
		dir := t.TempDir()
		disk := filepath.Join(dir, "bench.img")
		image(t, "create", disk, "64")
		image(t, "import-image", disk, "probe", program)
		vm := filepath.Join(dir, "netbench.vm")
		if err := os.WriteFile(vm, []byte(settings+" arg="+mib+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		image(t, "put", disk, vm, "netbench.vm")
		m := withDisk(t, disk)
		if attach != nil {
			attach()
		}
		m.send("start netbench")
		if out := m.until(prompt); !strings.Contains(out, "Started process") {
			t.Fatal(out)
		}
		return m
	}
	listener := start(true)
	for deadline := time.Now().Add(15 * time.Second); ; {
		listener.send("log netbench")
		out := listener.until(prompt)
		if strings.Contains(out, "listening ") {
			break
		}
		if strings.Contains(out, "exited") || time.Now().After(deadline) {
			t.Fatal("listener did not start", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
	finish := func(m *machine) {
		t.Helper()
		exit := m.until(prompt)
		m.send("log netbench")
		log := m.until(prompt)
		if !strings.Contains(exit, "netbench exited with status 0") || !strings.Contains(log, "all transfers verified") {
			t.Fatalf("netbench exit %s\nlog %s", exit, log)
		}
		if samples > 0 && !strings.Contains(log, "all latency probes verified") {
			t.Fatal(log)
		}
		t.Log(log)
		if !pair {
			// The guest on the shared address also has the controller's
			// counters, including frames lost before TCP saw them.
			m.send("net")
			t.Log(m.until(prompt))
		}
	}
	var dialer *machine
	if pair {
		dialer = start(false)
		finish(dialer)
	} else {
		peer := exec.CommandContext(t.Context(), "go", "run", "./netbench", "connect", fmt.Sprintf("127.0.0.1:%d", port), mib)
		if out, err := peer.CombinedOutput(); err != nil {
			t.Fatalf("host peer failed: %v\n%s", err, out)
		}
	}
	finish(listener)
	if dialer != nil {
		dialer.stop()
	}
	listener.stop()
}
