//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// frames reads what QEMU has recorded of the wire.
func frames(t *testing.T, path string) (list [][]byte) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for b = b[24:]; len(b) >= 16; {
		n := int(binary.LittleEndian.Uint32(b[8:]))
		if len(b) < 16+n {
			break
		}
		list = append(list, b[16:16+n])
		b = b[16+n:]
	}
	return list
}

// Guests with addresses of their own. QEMU's router gives them the ones after
// Capybara's, in the order in which they ask.
func TestGuestAddresses(t *testing.T) {
	board := os.Getenv("TEST_BOARD") != ""
	if os.Getenv("TEST_IMAGE") == "" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-addresses")
	}
	const linux = "linux# "
	udp := os.Getenv("TEST_ARCH") != "amd64"
	dir := t.TempDir()
	forward := "ipv6=off"
	to := func(protocol, address string, port int) string {
		t.Helper()
		var own int
		if protocol == "tcp" {
			own = freePort(t)
		} else {
			c, err := net.ListenPacket("udp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			own = c.LocalAddr().(*net.UDPAddr).Port
			c.Close()
		}
		forward += fmt.Sprintf(",hostfwd=%s:127.0.0.1:%d-%s:%d", protocol, own, address, port)
		return fmt.Sprintf("127.0.0.1:%d", own)
	}
	const first, second, fixed = "10.0.2.16", "10.0.2.17", "10.0.2.50"
	firstWeb, secondWeb, fixedWeb := to("tcp", first, 80), to("tcp", second, 80), to("tcp", fixed, 80)
	firstOther, firstClosed, firstMapped := to("tcp", first, 60001), to("tcp", first, 81), to("tcp", first, 8080)
	firstEcho, secondEcho := to("udp", first, 7), to("udp", second, 7)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))

	record := filepath.Join(dir, "wire")
	opts := []string{"-object", "filter-dump,id=record,netdev=net0,file=" + record}
	var m *machine
	image1 := "image=linux"
	var command func(string, map[string]any)
	if board {
		path := controlSocket(t)
		m, _ = bootCard(t, "roomette", append(opts, "-qmp", "unix:"+path+",server=on,wait=off")...)
		command, image1 = control(t, path), "guest=roomette"
	} else {
		path := filepath.Join(dir, "disk.img")
		image(t, "create", path, "1024")
		image(t, "import-image", path, "linux", os.Getenv("TEST_IMAGE"))
		m = boot(t, append(opts, diskArgs(path)...)...)
		checkKernel(t, m.until(prompt))
	}

	// network waits until net says something.
	network := func(want string) string {
		t.Helper()
		var got string
		for range 100 {
			m.send("net")
			if got = m.until(prompt); regexp.MustCompile(want).MatchString(got) {
				return got
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("no %q in %q", want, got)
		return ""
	}
	start := func(name string, id int) {
		t.Helper()
		m.send("start " + name)
		if got := m.until(prompt); !strings.Contains(got, fmt.Sprintf("Started process %d.", id)) {
			t.Fatal(got)
		}
	}
	// read returns what a port of the guest sends, or the error.
	read := func(address string) (string, error) {
		c, err := net.DialTimeout("tcp", address, 5*time.Second)
		if err != nil {
			return "", err
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(30 * time.Second))
		b, err := io.ReadAll(c)
		return string(b), err
	}
	expect := func(address, want string) {
		t.Helper()
		if got, err := read(address); err != nil || got != want {
			t.Fatalf("read %q, %v, want %q", got, err, want)
		}
	}
	serve := func(id int, name string) {
		t.Helper()
		m.attach(id, linux)
		for _, port := range []int{80, 60001} {
			// Debian's BusyBox, for AMD64, has another option for a server that stays.
			rest := fmt.Sprintf("-p %d -e echo %s-%d", port, name, port)
			m.ask(linux, fmt.Sprintf("(nc -lk %s || nc -ll %s) 2>/dev/null &", rest, rest), "")
			for i := 0; ; i++ {
				m.send(fmt.Sprintf("netstat -ltn | grep -c ':%d '", port))
				if got := m.until(linux); strings.Contains(got, "\n1\n") {
					break
				} else if i == 50 {
					t.Fatalf("nothing listens in the guest: %q", got)
				}
			}
		}
		if udp {
			m.ask(linux, "nc -u -l -p 7 -e cat &", "")
		}
		m.detach()
	}
	echo := func(address, text string) {
		t.Helper()
		c, err := net.Dial("udp4", address)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var got [100]byte
		for range 5 {
			c.Write([]byte(text))
			c.SetReadDeadline(time.Now().Add(3 * time.Second))
			if n, err := c.Read(got[:]); err == nil && string(got[:n]) == text {
				return
			}
		}
		t.Fatalf("no echo of %q", text)
	}

	m.expect("write one.vm network=own forward=8080:60001 "+image1, "")
	m.expect("write two.vm network=own "+image1, "")
	m.expect("write three.vm "+image1, "")
	free := m.free()
	if board {
		// Without a cable, a guest starts and waits for its address.
		command("set_link", map[string]any{"name": "net0", "up": false})
		time.Sleep(2 * time.Second)
		start("one", 1)
		time.Sleep(2 * time.Second)
		network(`one  .*\nIPv4  waiting for DHCP\n`)
		command("set_link", map[string]any{"name": "net0", "up": true})
	} else {
		start("one", 1)
	}
	mac := regexp.MustCompile(`one  (\S+)\nIPv4  10\.0\.2\.16/24  gateway 10\.0\.2\.2\n`)
	address := mac.FindStringSubmatch(network(mac.String()))[1]
	start("two", 2)
	network(`two  .*\nIPv4  10\.0\.2\.17/24`)
	start("three", 3)
	m.send("start one")
	if got := m.until(prompt); !strings.Contains(got, "A guest with this name runs already") {
		t.Fatal(got)
	}
	m.send("ps")
	if got := m.until(prompt); !regexp.MustCompile(`(?m)^1 .*  10\.0\.2\.16\n2 .*  10\.0\.2\.17\n3 .* \d$`).MatchString(got) {
		t.Fatal(got)
	}
	serve(1, "one")
	serve(2, "two")

	// The same ports at two addresses, none of them listed anywhere.
	for range 3 {
		expect(firstWeb, "one-80\n")
		expect(secondWeb, "two-80\n")
		expect(firstOther, "one-60001\n")
		expect(firstMapped, "one-60001\n")
	}
	if udp {
		echo(firstEcho, "to the first")
		echo(secondEcho, "to the second")
	} else {
		t.Log("not tested here: UDP, for which this BusyBox has no server")
	}
	begin := time.Now()
	if got, err := read(firstClosed); got != "" || time.Since(begin) > 20*time.Second {
		t.Fatalf("a closed port says %q, %v after %v", got, err, time.Since(begin))
	}
	m.send("ping " + first)
	if got := m.until(prompt); !strings.Contains(got, "32 bytes from "+first) {
		t.Fatal(got)
	}

	// Between guests, to the host, and from a guest with Capybara's address.
	for id, other := range map[int]string{1: second, 2: first, 3: first} {
		m.attach(id, linux)
		m.ask(linux, "nc -w 20 "+other+" 80 </dev/null", map[string]string{first: "\none-80\n", second: "\ntwo-80\n"}[other])
		m.ask(linux, "nc -w 20 "+other+" 81 </dev/null; echo code $?", "\ncode 1\n")
		m.ask(linux, "ping -c 1 -W 5 "+other, "1 packets received")
		checkGuestNetwork(t, "roomette", func(cmd, want string) { t.Helper(); m.ask(linux, cmd, want) })
		m.detach()
	}
	m.expect("kill 3", "")

	// A fixed address, if nobody has it.
	m.expect("write taken.vm address="+first+"/24,10.0.2.2 "+image1, "")
	m.send("start taken")
	if got := m.until(prompt); !strings.Contains(got, "in use on this machine") {
		t.Fatal(got)
	}
	m.expect("write router.vm address=10.0.2.2/24 "+image1, "")
	start("router", 3)
	network(`router  .*\nIPv4  the address is in use by 52:55:0a:00:02:02\n`)
	m.expect("kill 3", "")
	m.expect("write fixed.vm address="+fixed+"/24,10.0.2.2 "+image1, "")
	start("fixed", 3)
	network(`fixed  .*\nIPv4  10\.0\.2\.50/24  gateway 10\.0\.2\.2\n`)
	serve(3, "fixed")
	expect(fixedWeb, "fixed-80\n")
	m.expect("kill 3", "")

	// The end of one leaves the other alone. Its address comes back.
	m.expect("kill 1", "")
	if got := network(`two  `); strings.Contains(got, "one  ") {
		t.Fatal(got)
	}
	expect(secondWeb, "two-80\n")
	start("one", 1)
	if again := mac.FindStringSubmatch(network(mac.String()))[1]; again != address {
		t.Fatalf("the MAC changed from %s to %s", address, again)
	}
	serve(1, "one")
	expect(firstWeb, "one-80\n")
	expect(secondWeb, "two-80\n")
	m.expect("kill 1", "")
	m.expect("kill 2", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()

	// Look at the wire. Each host sends with its own addresses, and what is
	// between two of them never gets there.
	hosts := map[string]netip.Addr{}
	var names, released []string
	for _, f := range frames(t, record) {
		from := net.HardwareAddr(f[6:12]).String()
		if len(f) < 42 || strings.HasPrefix(from, "52:55:") { // QEMU's own
			continue
		}
		var ip netip.Addr
		switch binary.BigEndian.Uint16(f[12:]) {
		case 0x0800:
			ip = netip.AddrFrom4([4]byte(f[26:30]))
			if to := netip.AddrFrom4([4]byte(f[30:34])); to == netip.MustParseAddr(first) || to == netip.MustParseAddr(second) || to == netip.MustParseAddr("10.0.2.15") {
				t.Errorf("%v sent something to %v over the wire", ip, to)
			}
			if f[23] == 17 && binary.BigEndian.Uint16(f[36:]) == 67 {
				options := f[42+240:]
				if options[2] == 7 {
					released = append(released, ip.String())
				}
				if at := bytes.Index(options, []byte{12}); options[2] == 1 && at >= 0 {
					names = append(names, string(options[at+2:][:options[at+1]]))
				}
			}
		case 0x0806:
			ip = netip.AddrFrom4([4]byte(f[28:32]))
		}
		if ip.IsUnspecified() {
			continue
		}
		if known, ok := hosts[from]; ok && known != ip {
			t.Fatalf("%s sends as %v and as %v", from, known, ip)
		}
		hosts[from] = ip
	}
	if len(hosts) != 4 || hosts[address] != netip.MustParseAddr(first) {
		t.Fatalf("hosts on the wire: %v", hosts)
	}
	if got := strings.Join(released, " "); got != first+" "+first+" "+second {
		t.Fatalf("released %s", got)
	}
	if got := strings.Join(names, " "); !strings.Contains(got, "capybara") || !strings.Contains(got, "one") || !strings.Contains(got, "two") {
		t.Fatalf("names in DHCP: %s", got)
	}
}

// Programs try to use addresses that are not theirs, and all sockets.
func TestHostileNetwork(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-processes")
	}
	const probe = "probe> "
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	free := m.free()
	m.expect("write own.vm network=own", "")
	m.expect("write shared.vm", "")
	m.send("start own")
	m.until(prompt)
	for i := 0; ; i++ {
		m.send("net")
		if strings.Contains(m.until(prompt), "10.0.2.16/24") {
			break
		} else if i == 100 {
			t.Fatal("no address")
		}
		time.Sleep(100 * time.Millisecond)
	}
	m.send("start shared")
	m.until(prompt)
	m.attach(1, probe)
	m.ask(probe, "sockets 10.0.2.15 own", "sockets survived\n")
	m.detach()
	// That took no socket from Capybara.
	m.send("ping 10.0.2.2")
	if got := m.until(prompt); !strings.Contains(got, "32 bytes from 10.0.2.2") {
		t.Fatal(got)
	}
	m.attach(2, probe)
	m.ask(probe, "sockets 10.0.2.16", "sockets survived\n")
	m.detach()
	m.expect("kill 1", "")
	m.expect("kill 2", "")
	m.send("ping 10.0.2.2")
	if got := m.until(prompt); !strings.Contains(got, "32 bytes from 10.0.2.2") {
		t.Fatal(got)
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
