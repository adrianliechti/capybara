//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// QEMU's user network presents the forwarded connection to Capybara as
// 10.0.2.2. Only an ephemeral port on the test runner's loopback is open.
func nfsPort(t *testing.T) int {
	t.Helper()
	flags := os.Getenv("QEMUFLAGS")
	if os.Getenv("NETWORK") != "on" || !strings.Contains(flags, "ipv6=off") || os.Getenv("TEST_BOARD") != "" {
		t.Skip("needs QEMU user networking")
	}
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,restrict=on,hostfwd=tcp:127.0.0.1:%d-:2049", port)
	t.Setenv("QEMUFLAGS", strings.Replace(flags, "ipv6=off", forward, 1))
	return port
}

func (m *machine) startNFS() {
	m.t.Helper()
	m.ask(prompt, "nfs on", "No exports.")
	for range 160 {
		m.send("nfs")
		s := m.until(prompt)
		if strings.Contains(s, "NFSv4.2 on TCP 2049\n") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.t.Fatal("NFS did not start")
}

// Send a record-marked NFSv4 NULL call. The host side of QEMU can
// complete a TCP handshake even when the guest refuses the connection.
func checkNFS(t *testing.T, port int, allowed bool) {
	t.Helper()
	c, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	words := func(v ...uint32) []byte {
		var b []byte
		for _, w := range v {
			b = binary.BigEndian.AppendUint32(b, w)
		}
		return b
	}
	const xid = 0x98765432
	_, err = c.Write(words(0x80000028, xid, 0, 2, 100003, 4, 0, 0, 0, 0, 0))
	want := words(0x80000018, xid, 1, 0, 0, 0, 0)
	got := make([]byte, len(want))
	if err == nil {
		_, err = io.ReadFull(c, got)
	}
	if allowed && (err != nil || !bytes.Equal(got, want)) || !allowed && err == nil {
		t.Fatalf("NFS NULL, allowed=%t: %x, %v", allowed, got, err)
	}
}

func TestNFS(t *testing.T) {
	port := nfsPort(t)
	path := filepath.Join(t.TempDir(), "main.img")
	image(t, "create", path, "1024")
	m := withDisk(t, path)
	m.expect("nfs", "NFS is off. Use nfs on to start.\n")
	m.ask(prompt, "nfs add docs /docs *", "Start the service")
	m.expect("mkdir docs", "")
	m.expect("mkdir other", "")
	m.expect("write docs/hello from-capybara", "")
	m.expect("write other/hello replacement", "")
	m.startNFS()
	checkNFS(t, port, false)
	m.ask(prompt, "nfs add bad /docs", "usage: nfs")
	m.ask(prompt, "nfs add bad /docs 10.0.2.2/24", "usage: nfs")
	for _, name := range []string{"/.ssh", "/update", "/.volumes", "/mnt", "/etc", "/proc", "/dev", "/password", m.rootAlias()} {
		m.ask(prompt, "nfs add bad "+name+" *", "Choose an ordinary directory")
	}
	m.ask(prompt, "nfs add secret /other 10.0.3.0/24", "/secret  /other  10.0.3.0/24  read-write")
	checkNFS(t, port, false)
	m.ask(prompt, "nfs add docs /docs 10.0.2.0/24", "/docs  /docs  10.0.2.0/24  read-write")
	m.ask(prompt, "nfs add docs /other *", "name already in use")
	checkNFS(t, port, true)
	m.ask(prompt, "nfs remove docs", "/secret")
	checkNFS(t, port, false)
	m.ask(prompt, "nfs add docs /docs 10.0.2.2", "/docs  /docs  10.0.2.2  read-write")
	checkNFS(t, port, true)
	m.expect("mv docs gone", "")
	m.expect("mkdir docs", "")
	m.ask(prompt, "nfs", "/docs  /docs  10.0.2.2  stale")
	m.ask(prompt, "nfs remove docs", "/secret")
	m.ask(prompt, "nfs add / / '*'", "/  /  *  read-write")
	checkNFS(t, port, true)
	m.ask(prompt, "nfs remove /", "/secret")
	checkNFS(t, port, false)
	m.ask(prompt, "nfs add / *", "/  /  *  read-write")
	checkNFS(t, port, true)
	m.expect("nfs off", "NFS is off.\n")
	checkNFS(t, port, false)
	m.startNFS()
	checkNFS(t, port, false)
	m.expect("nfs off", "NFS is off.\n")
	m.stop()
}
