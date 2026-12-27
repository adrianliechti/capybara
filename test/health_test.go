//go:build integration

package test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The command temp and the fan of a Pi 5. The emulator lets a test heat the
// chip, but has no fan and no weak power supply.
func TestTemperature(t *testing.T) {
	path, socket := filepath.Join(t.TempDir(), "data.img"), controlSocket(t)
	image(t, "create", path)
	m := boot(t, append(diskArgs(path), "-qmp", "unix:"+socket+",server=on,wait=off")...)
	m.until(prompt)
	switch os.Getenv("TEST_BOARD") {
	case "":
		m.expect("temp", "This machine has no sensor that Capybara can read.\n")
	case "pi4":
		m.send("temp")
		if got := m.until(prompt); !strings.Contains(got, " C\nno warnings since the start\n") {
			t.Fatal(got)
		}
	case "pi5":
		time.Sleep(4 * time.Second) // the fan starts at full speed
		command := control(t, socket)
		for _, c := range []struct {
			milli int
			want  string
		}{
			{24850, "24.8 C\nfan off, none found\n"},
			{62250, "62.2 C\nfan 49 %, none found\n"},
			{56750, "56.7 C\nfan 49 %, none found\n"}, // not slower yet
			{51800, "51.8 C\nfan 29 %, none found\n"},
			{78750, "78.7 C\nfan 98 %, none found\n"},
			{130000, "The sensor has no temperature\nfan 100 %, none found\n"},
			{29800, "29.8 C\nfan off, none found\n"},
		} {
			command("qom-set", map[string]any{"path": "/machine/soc/avs-monitor", "property": "temperature", "value": c.milli})
			time.Sleep(2 * time.Second)
			m.expect("temp", c.want+"no warnings since the start\n")
		}
		// Without a watchdog nobody would help a kernel that hangs.
		m.expect("touch crash.stop", "")
		time.Sleep(2 * time.Second)
		m.expect("temp", "29.8 C\nfan 100 %, none found\nno warnings since the start\n")
		m.expect("rm crash.stop", "")
		time.Sleep(2 * time.Second)
		m.expect("temp", "29.8 C\nfan off, none found\nno warnings since the start\n")
	}
	m.stop()
}

// A short press does the same as the command poweroff, whoever has the console.
func TestPowerButton(t *testing.T) {
	pi := os.Getenv("TEST_BOARD") == "pi5"
	if !pi && !strings.Contains(os.Getenv("QEMUFLAGS"), "q35") {
		t.Skip("this machine has no button that the kernel knows")
	}
	disk := filepath.Join(t.TempDir(), "data.img")
	image(t, "create", disk)
	start := func(args []string) (*machine, func()) {
		socket := controlSocket(t)
		m := boot(t, append(args, "-qmp", "unix:"+socket+",server=on,wait=off")...)
		m.until(prompt)
		command := control(t, socket)
		return m, func() { command("system_powerdown", map[string]any{}) }
	}
	off := func(m *machine) {
		t.Helper()
		m.until("\nPower button.\nPowering off.\n")
		if err := m.cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}

	m, press := start(diskArgs(disk))
	press() // too early
	time.Sleep(5 * time.Second)
	m.expect("write note kept", "")
	press()
	off(m)

	m, press = start(diskArgs(disk))
	m.expect("cat note", "kept\n")
	asked, done := make(chan bool), make(chan bool)
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(asked)
		<-done
	}))
	defer server.Close()
	defer close(done)
	time.Sleep(4 * time.Second)
	m.send("wget " + guestURL(server))
	<-asked
	press()
	off(m)

	if !pi {
		return
	}
	path := filepath.Join(t.TempDir(), "card.img")
	card(t, "default", path)
	if err := os.Truncate(path, 4<<30); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "capybara-base/", "capybara-default/", 1))
	m, press = start([]string{"-drive", "if=sd,format=raw,file=" + path})
	m.guestShell()
	m.send("mola")
	m.until(linux)
	time.Sleep(4 * time.Second)
	press()
	off(m)
}
