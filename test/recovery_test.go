//go:build integration

package test

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// again waits for the shell after a crash and returns what the start said.
func (m *machine) again() string {
	m.t.Helper()
	m.until("\nCapybara OS  /  ")
	return m.until(prompt)
}

// crashLog reads the file, which has prompts itself.
func (m *machine) crashLog() string {
	m.t.Helper()
	m.send("cat crash.log")
	m.send("cat its.end")
	return m.until("cat its.end\nerror: file not found\n" + prompt)
}

// The kernel says why it crashed, starts again, and has the message in a file.
// After three crashes in a row no guest starts by itself.
func TestCrash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.img")
	image(t, "create", path)
	m := withDisk(t, path)
	m.crashes = true
	m.send("help")
	if got := m.until(prompt); strings.Contains(got, "crash") {
		t.Fatal(got)
	}
	// It cannot start, and the shell says so whenever it tries.
	m.expect("write web.vm image=none autostart=on", "")
	causes := []struct{ cmd, want string }{
		{"crash panic", "Kernel panic: the command crash wanted it\nCalls from 0x"},
		{"crash exception", "Kernel exception "},
		{"crash hang 1", "Kernel panic: no sign of life from CPU 1\n"},
	}
	if os.Getenv("TEST_CPUS") == "1" {
		causes[2] = causes[1]
	}
	for i, c := range causes {
		m.send(c.cmd)
		if got := m.until("The machine starts again in 5 s.\n"); !strings.Contains(got, c.want) {
			t.Fatal(got)
		}
		got := m.again()
		if !strings.Contains(got, "\nThe kernel crashed on 20") || !strings.Contains(got, c.want) || !strings.Contains(got, "See the file crash.log") {
			t.Fatal(got)
		}
		if third := i == 2; strings.Contains(got, "\nweb: ") == third || strings.Contains(got, "crash 3 in a row") != third {
			t.Fatalf("start after %d crashes: %s", i+1, got)
		}
	}
	m.send("ps")
	if got := m.until(prompt); !strings.Contains(got, "Guests did not start by themselves after crash 3 in a row") {
		t.Fatal(got)
	}
	got := m.crashLog()
	if strings.Count(got, "=== The kernel crashed on ") != len(causes) {
		t.Fatal(got)
	}
	for i, c := range causes {
		at := strings.Index(got, "capybara:/> "+c.cmd+"\n") // the newest is first
		if at < 0 || !strings.Contains(got[at:], c.want) || i > 0 && at > strings.Index(got, "capybara:/> "+causes[i-1].cmd+"\n") {
			t.Fatalf("crash %d in %s", i+1, got)
		}
	}

	// Somebody wants the machine to start again, so all is well.
	m.send("reboot")
	if got := m.again(); strings.Contains(got, "crash") || !strings.Contains(got, "\nweb: ") {
		t.Fatal(got)
	}
	// With this file the machine waits for somebody to look.
	m.expect("touch crash.stop", "")
	time.Sleep(2 * time.Second)
	m.send("crash")
	if got := m.until(prompt); !strings.Contains(got, "crashes in a row 0\n") || strings.Contains(got, "watchdog on") {
		t.Fatal(got)
	}
	m.send("crash panic")
	m.until("Kernel panic: ")
	m.until("\nCalls from ")
	if os.Getenv("TEST_BOARD") != "" {
		// A board stays on for its screen, longer than the watchdog has.
		time.AfterFunc(20*time.Second, func() { m.cmd.Process.Kill() })
	}
	rest, _ := io.ReadAll(m.out)
	if strings.Contains(string(rest), "Capybara") || strings.Contains(string(rest), "starts again") {
		t.Fatalf("%s", rest)
	}
	if err := m.cmd.Wait(); os.Getenv("TEST_BOARD") == "" && err != nil {
		t.Fatal(err)
	}
}

// Nothing in the kernel runs any more, so only a watchdog can help.
func TestHang(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.img")
	if os.Getenv("TEST_BOARD") != "" {
		image(t, "create", path) // has volumes anyway
	} else {
		image(t, "create", path, "1024")
	}
	m := withDisk(t, path)
	m.send("crash")
	if got := m.until(prompt); !strings.Contains(got, "watchdog on") {
		m.stop()
		t.Skip("this machine has no watchdog")
	}
	// It lets a machine live that has nothing to do, and one with a long job.
	start := time.Now()
	for time.Since(start) < 20*time.Second {
		time.Sleep(4 * time.Second)
		m.expect("ls", "dir  mnt/\n")
	}
	m.send("disk test 64")
	if got := m.until(prompt); !strings.Contains(got, "read  64 MiB") {
		t.Fatal(got)
	}
	time.Sleep(2 * time.Second) // the kernel keeps the console once a second
	start = time.Now()
	m.crashes = true
	m.send("crash hang")
	got := m.again()
	t.Logf("the watchdog took %v", time.Since(start))
	want := "and the watchdog reset the machine"
	if os.Getenv("TEST_BOARD") == "pi4" {
		want = "It hung, or somebody reset the machine" // QEMU's Pi 4 does not tell
	}
	if !strings.Contains(got, "\nThe kernel stopped without a message") || !strings.Contains(got, want) {
		t.Fatal(got)
	}
	if got := m.crashLog(); !strings.Contains(got, "=== The kernel stopped without a message") || !strings.Contains(got, "read  64 MiB") {
		t.Fatal(got)
	}
	m.stop()
}

// The serial line and the screen show what happens before a guest's image
// comes from a slow card.
func TestBoardOutput(t *testing.T) {
	if os.Getenv("TEST_BOARD") == "" || onNVMe() {
		t.Skip("run make test-pi4 or test-pi5")
	}
	path := filepath.Join(t.TempDir(), "card.img")
	image(t, "create", path)
	image(t, "import-image", path, "slow", os.Getenv("TEST_IMAGE"))
	vm := filepath.Join(t.TempDir(), "vm")
	if err := os.WriteFile(vm, []byte("image=slow autostart=on"), 0o600); err != nil {
		t.Fatal(err)
	}
	image(t, "put", path, vm, "slow.vm")
	image(t, "put", path, vm, "password") // any file, so nobody has to choose one
	m := boot(t, "-drive", "if=sd,format=raw,throttling.bps-read=15000000,file="+path)
	m.until("Capybara OS  /  ")
	start := time.Now()
	m.until("slow: Started process 1.\n")
	if d := time.Since(start); d < 2*time.Second {
		t.Fatalf("the output came %v before the end of a slow start", d)
	}
	m.until(prompt)
	m.stop()
}

// Guests start again after an error if they are to, and always after a reboot.
// Whoever ends one keeps it off.
func TestRestart(t *testing.T) {
	kind := os.Getenv("TEST_GUEST")
	if kind != "mola" && kind != "probe" {
		t.Skip("run make test-processes")
	}
	t.Parallel()
	path := filepath.Join(t.TempDir(), "data.img")
	image(t, "create", path)
	guest := map[string]string{"mola": linux, "probe": probe}[kind]
	m := boot(t, diskArgs(path)...)
	m.until(guest)
	m.key(stopKey)
	m.until(prompt)
	m.expect("write p.vm guest=mola restart=on", "")
	m.expect("write once.vm guest=mola", "")
	free := m.free()
	start := func(name string) {
		t.Helper()
		m.send("start " + name)
		if got := m.until(prompt); !strings.Contains(got, "Started process 1.") {
			t.Fatal(got)
		}
		m.attach(1, guest)
	}
	// off checks that nothing starts it again.
	off := func() {
		t.Helper()
		time.Sleep(2500 * time.Millisecond)
		m.expect("ps", "ID  NAME      CPU ms  MEMORY KiB  CPU  ADDRESS\n")
		if got := m.free(); got != free {
			t.Fatalf("%d KiB are free, %d before", got, free)
		}
	}
	type end struct{ cmd, why string }
	ends := []end{
		{"exit 7", "an error"},
		{"peek 0x40080000", "an error for which the kernel ended it"},
		{"eat", "an error for which the kernel ended it"},
		{"exit 2", "a crash of Roomette"},
	}
	well := "exit 0"
	if kind == "mola" {
		well = "/run/kw-lower/bin/poweroff -f"
		ends = []end{{"/run/kw-lower/bin/halt -f", "an error"}, {"echo c >/proc/sysrq-trigger", "a panic of its Linux"}, {"/run/kw-lower/bin/reboot -f", "a reboot"}}
	}
	start("p")
	for i, e := range ends {
		m.send(e.cmd)
		m.until(fmt.Sprintf("\np starts again in %d s, after %s.\n", 1<<i, e.why))
		m.until("\np runs again as process 1.\n" + prompt)
		m.send("ps")
		if got := m.until(prompt); !strings.Contains(got, fmt.Sprintf("restarts %d, the last after %s\n", i+1, e.why)) {
			t.Fatal(got)
		}
		m.send("log p")
		if got := m.until(prompt); !strings.Contains(got, "Capybara started this guest again after "+e.why) {
			t.Fatal(got)
		}
		m.attach(1, guest)
	}
	m.send(well)
	m.until("Roomette exited with status 0\n")
	// An active shadow MMU prints its counters between the exit and the prompt.
	if tail := m.until(prompt); tail != prompt {
		report, rest, ok := strings.Cut(tail, "\n")
		if !ok || rest != prompt || !strings.HasPrefix(report, os.Getenv("TEST_ARCH")+" shadow MMU: runs=") {
			t.Fatal(tail)
		}
	}
	off()

	start("p")
	m.send(ends[0].cmd)
	m.until("p starts again in 1 s, ")
	m.until(prompt)
	m.expect("kill p", "")
	off()
	start("p")
	m.detach()
	m.expect("kill p", "")
	off()
	start("p")
	m.key(stopKey)
	m.until(prompt)
	off()
	m.expect("kill p", "no such process, try ps\n")

	start("once")
	m.send(ends[1].cmd)
	m.until(prompt)
	off()
	if kind == "mola" {
		start("once")
		m.send("/run/kw-lower/bin/reboot -f")
		m.until("once starts again now, after a reboot.\n")
		m.until(guest) // it has the console again
		m.send(well)
		m.until(prompt)
		off()
	}
	m.stop()
}
