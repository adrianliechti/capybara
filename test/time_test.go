//go:build integration

package test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// clock is a time server on this computer whose time is far from the real one.
type clock struct {
	t      *testing.T
	conn   net.PacketConn
	offset atomic.Int64 // ns, or zero to give no answer
	asked  atomic.Int32
}

func newClock(t *testing.T) *clock {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	c := &clock{t: t, conn: conn}
	go c.serve()
	return c
}

func (c *clock) serve() {
	for {
		var b [128]byte
		n, from, err := c.conn.ReadFrom(b[:])
		if err != nil {
			return
		}
		c.asked.Add(1)
		if n != 48 || b[0] != 0x23 {
			c.t.Errorf("not a request for the time: %x", b[:n])
			continue
		}
		offset := c.offset.Load()
		if offset == 0 {
			continue
		}
		copy(b[24:32], b[40:48])
		b[0], b[1] = 0x24, 1
		now := time.Now().Add(time.Duration(offset))
		for at := 16; at < 48; at += 8 {
			if at != 24 {
				binary.BigEndian.PutUint32(b[at:], uint32(now.Unix()+2208988800))
				binary.BigEndian.PutUint32(b[at+4:], uint32(uint64(now.Nanosecond())<<32/1e9))
			}
		}
		c.conn.WriteTo(b[:48], from)
	}
}

func (c *clock) address() string {
	return fmt.Sprint("10.0.2.2:", c.conn.LocalAddr().(*net.UDPAddr).Port)
}

// set has the server give the time from a date on.
func (c *clock) set(date string) time.Time {
	c.t.Helper()
	at, err := time.Parse(time.DateOnly, date)
	if err != nil {
		c.t.Fatal(err)
	}
	c.offset.Store(int64(time.Until(at)))
	return at
}

// disk returns one whose system asks this server.
func (c *clock) disk() string {
	c.t.Helper()
	dir := c.t.TempDir()
	path, file := filepath.Join(dir, "disk.img"), filepath.Join(dir, "server")
	if err := os.WriteFile(file, []byte(c.address()+"\n"), 0o644); err != nil {
		c.t.Fatal(err)
	}
	image(c.t, "create", path, "1024")
	image(c.t, "put", path, file, "time.server")
	return path
}

type shownDate struct {
	time       time.Time
	text       string
	ago        int     // seconds, or -1
	correction float64 // seconds
}

func (m *machine) date() shownDate {
	m.t.Helper()
	m.send("date")
	d := shownDate{text: m.until(prompt), ago: -1}
	lines := strings.Split(d.text, "\n")
	var err error
	if d.time, err = time.Parse(time.DateTime+" MST", lines[1]); err != nil || len(lines) != 5 {
		m.t.Fatalf("date: %v, %s", err, d.text)
	}
	if match := regexp.MustCompile(`source  a time server, (\d+) s ago, corrected by ([+-]\d+\.\d{3}) s\n`).FindStringSubmatch(d.text); match != nil {
		d.ago, _ = strconv.Atoi(match[1])
		d.correction, _ = strconv.ParseFloat(match[2], 64)
	}
	return d
}

// sync asks the server now and waits for the correction.
func (m *machine) sync(from time.Time) shownDate {
	m.t.Helper()
	m.send("date sync")
	m.until(prompt)
	for range 100 {
		d := m.date()
		if ahead := d.time.Sub(from); d.ago >= 0 && ahead >= -time.Second && ahead < 5*time.Minute {
			return d
		}
		time.Sleep(100 * time.Millisecond)
	}
	m.t.Fatalf("the clock did not follow the server: %s", m.date().text)
	return shownDate{}
}

func TestTime(t *testing.T) {
	if os.Getenv("NETWORK") == "off" {
		m := boot(t)
		m.until(prompt)
		if got := m.date(); time.Since(got.time).Abs() > time.Minute || !strings.Contains(got.text, "source  the machine's clock\nserver  none before there is a network\n") {
			t.Fatal(got.text)
		}
		m.expect("date sync", "network offline\n")
		m.stop()
		return
	}
	server := newClock(t)
	from := server.set("2040-06-01") // the seconds of NTP start again before
	m := withDisk(t, server.disk())
	// The first request needs no command.
	var got shownDate
	for range 100 {
		if got = m.date(); got.ago >= 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	want := time.Now().Add(time.Duration(server.offset.Load()))
	if got.time.Sub(want).Abs() > 5*time.Second || got.correction < 10*365*86400 || !strings.Contains(got.text, "server  "+server.address()+", again in 17 min\n") {
		t.Fatalf("want %v, got %s", want, got.text)
	}
	t.Log(got.text)
	// How long ago that was does not follow the wall clock.
	time.Sleep(2 * time.Second)
	if later := m.date(); later.ago < got.ago+1 || later.ago > got.ago+30 || later.time.Sub(got.time) < time.Second || later.time.Sub(got.time) > 30*time.Second {
		t.Fatalf("first %s, then %s", got.text, later.text)
	}

	// A program compares the time with a certificate.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: from.AddDate(-20, 0, 0), NotAfter: from.AddDate(-5, 0, 0), IPAddresses: []net.IP{{10, 0, 2, 2}}}
	cert, err := x509.CreateCertificate(rand.Reader, &template, &template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewUnstartedServer(http.NotFoundHandler())
	web.Config.ErrorLog = log.New(io.Discard, "", 0)
	web.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}
	web.StartTLS()
	defer web.Close()
	fetch := func(want string) {
		t.Helper()
		m.send("wget " + guestURL(web))
		if got := m.until(prompt); !strings.Contains(got, want) {
			t.Fatalf("no %q in %s", want, got)
		}
	}
	fetch("certificate has expired or is not yet valid: current time 2040-06-01T00:0")

	// The clock may also go back, but not to before the kernel was built.
	from = server.set("2030-01-01")
	if got := m.sync(from); got.correction > -10*365*86400 {
		t.Fatal(got.text)
	}
	fetch("certificate signed by unknown authority")
	server.set("2020-01-01")
	m.send("date sync")
	m.until(prompt)
	var bad shownDate
	for range 100 {
		if bad = m.date(); strings.Contains(bad.text, "its time is wrong") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(bad.text, ", its time is wrong, again in 1") || bad.time.Year() != 2030 {
		t.Fatal(bad.text)
	}

	// Another server, or none.
	m.expect("date now", "usage: date [sync]\n")
	m.expect("write time.server nobody:0", "")
	m.send("date sync")
	if got := m.until(prompt); !strings.Contains(got, "\nserver  nobody:0, not a valid name, again in ") {
		t.Fatal(got)
	}
	m.expect("write time.server off", "")
	m.send("date sync")
	if got := m.until(prompt); !strings.HasSuffix(got, "\nserver  off, by the file time.server\n"+prompt) {
		t.Fatal(got)
	}
	asked := server.asked.Load()
	m.send("reboot")
	m.until(prompt)
	m.send("wget " + strings.Replace(guestURL(web), "https", "http", 1)) // gives it time to ask
	m.until(prompt)
	// Only a Pi 5 keeps the better time in its own clock. A Pi 4 has none.
	source, year := "the machine's clock", time.Now().Year()
	switch os.Getenv("TEST_BOARD") {
	case "pi4":
		source = "the date of this build, as the machine does not know the time"
	case "pi5":
		year = 2030
	}
	if got := m.date(); got.time.Year() != year || !strings.HasSuffix(got.text, "\nsource  "+source+"\nserver  off, by the file time.server\n"+prompt) || server.asked.Load() != asked {
		t.Fatal(got.text)
	}
	m.stop()
}

// Processes that run already follow the wall clock, on every CPU and without
// reading half of a change. Their monotonic clock goes on.
func TestTimeInProcess(t *testing.T) {
	cpus := os.Getenv("TEST_CPUS")
	if os.Getenv("TEST_GUEST") != "probe" {
		t.Skip("run make test-processes")
	}
	const probe = "probe> "
	server := newClock(t)
	m := boot(t, diskArgs(server.disk())...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	m.expect("write all.vm cpus="+cpus, "")
	for i := range 2 { // two processes at a time
		m.send("start all")
		m.until(prompt)
		m.attach(i+1, probe)
		m.detach()
	}
	for _, date := range []string{"2040-06-01", "2030-01-01", "2035-01-01"} {
		for i := range 2 {
			m.send(fmt.Sprint("attach ", i+1))
			// The console repeats what earlier rounds wrote.
			m.marks++
			mark := fmt.Sprint("mark-", m.marks)
			m.send("echo " + mark)
			m.until(mark + "\n" + probe)
			m.send("clock")
			m.until("watching\n")
			m.detach()
		}
		correction := m.sync(server.set(date)).correction
		for i := range 2 {
			m.marks++
			mark := fmt.Sprint("mark-", m.marks)
			m.send(fmt.Sprint("attach ", i+1))
			m.send("echo " + mark)
			out := m.until(mark + "\n" + probe)
			out = out[strings.LastIndex(out, "watching\n"):]
			got := regexp.MustCompile(`^watching\nmoved by (-?\d+) s on (\d+) CPUs\n`).FindStringSubmatch(out)
			if got == nil || got[2] != cpus {
				t.Fatalf("process %d in %s: %s", i+1, date, out)
			}
			if moved, _ := strconv.ParseFloat(got[1], 64); moved < correction-1 || moved > correction+1 {
				t.Errorf("process %d moved by %s s, and the kernel by %f", i+1, got[1], correction)
			}
			t.Logf("process %d: %s", i+1, got[0][9:])
			m.detach()
		}
	}
	m.stop()
}

// Linux in a guest that runs already gets the time as well.
func TestTimeInGuest(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "roomette" {
		t.Skip("run make test-processes")
	}
	const linux = "linux# "
	server := newClock(t)
	m := boot(t, diskArgs(server.disk())...)
	checkKernel(t, m.until(linux))
	clocks := func() (at time.Time, uptime float64) {
		t.Helper()
		m.send("echo clocks $(date +%s) $(cat /proc/uptime)")
		got := m.until(linux)
		match := regexp.MustCompile(`\nclocks (\d+) ([\d.]+) `).FindStringSubmatch(got)
		if match == nil {
			t.Fatal(got)
		}
		seconds, _ := strconv.ParseInt(match[1], 10, 64)
		uptime, _ = strconv.ParseFloat(match[2], 64)
		return time.Unix(seconds, 0), uptime
	}
	begin := time.Now()
	at, uptime := clocks()
	if time.Since(at).Abs() > time.Minute {
		t.Fatalf("the guest starts at %v", at)
	}
	m.detach()
	for _, date := range []string{"2040-06-01", "2030-01-01"} {
		from := server.set(date)
		m.sync(from)
		m.attach(1, linux)
		for try := 0; ; try++ {
			if at, _ = clocks(); at.Sub(from) >= 0 && at.Sub(from) < 5*time.Minute {
				break
			}
			if try == 50 {
				t.Fatalf("%v in the guest, and %v at the server", at, from)
			}
			time.Sleep(200 * time.Millisecond)
		}
		_, now := clocks()
		if passed := time.Since(begin).Seconds(); now < uptime || now-uptime > passed+5 {
			t.Fatalf("Linux counted %f s in %f s", now-uptime, passed)
		}
		t.Logf("%v in the guest, up %.1f s", at.UTC(), now)
		m.detach()
	}
	m.stop()
}
