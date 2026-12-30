//go:build integration

package test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	// linux is the prompt of Mola's shell, and tools has it find what BusyBox
	// has and Debian does not.
	linux = "mola# "
	tools = "PATH=$PATH:/run/kw-lower/bin"
	// probe is the prompt of process/probe.go.
	probe = "probe> "

	detachKey = 20
	stopKey   = 29
)

func (m *machine) key(ch byte) {
	m.t.Helper()
	if _, err := m.in.Write([]byte{ch}); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) detach() {
	m.t.Helper()
	m.key(detachKey)
	if got := m.until(prompt); !strings.Contains(got, "Detached from process ") {
		m.t.Fatalf("detach: %q", got)
	}
}

// attach waits for a new prompt, after the output that Capybara repeats.
func (m *machine) attach(id int, guestPrompt string) {
	m.t.Helper()
	m.marks++
	mark := fmt.Sprint("mark-", m.marks)
	m.send(fmt.Sprint("attach ", id))
	m.send("echo " + mark)
	before := "\n" // or it is the command that comes back before the prompt
	if guestPrompt == probe {
		before = probe // which repeats no commands
	}
	m.until(before + mark + "\n" + guestPrompt)
}

// ask runs a command in the attached guest.
func (m *machine) ask(guestPrompt, cmd, want string) {
	m.t.Helper()
	m.send(cmd)
	if got := m.until(guestPrompt); !strings.Contains(got, want) {
		m.t.Fatalf("%s returned %q, want %q", cmd, got, want)
	}
}

func (m *machine) free() int {
	m.t.Helper()
	m.send("mem")
	got := m.until(prompt)
	match := regexp.MustCompile(`free (\d+) KiB`).FindStringSubmatch(got)
	if match == nil {
		m.t.Fatalf("mem: %q", got)
	}
	n, _ := strconv.Atoi(match[1])
	return n
}

// bootGuests returns at the shell without a running guest, and the memory
// that is free then.
func bootGuests(t *testing.T, guestPrompt string) (*machine, int) {
	t.Helper()
	m := boot(t)
	checkKernel(t, m.until(guestPrompt))
	m.key(stopKey)
	m.until(prompt)
	return m, m.free()
}

// Two Linux guests take turns, and the end of one leaves the other alone.
func TestTwoGuests(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "mola" {
		t.Skip("run make test-processes")
	}
	t.Parallel()
	m, free := bootGuests(t, linux)
	for i := range 2 {
		m.send("start mola")
		if got := m.until(prompt); !strings.Contains(got, fmt.Sprintf("Started process %d.", i+1)) {
			t.Fatal(got)
		}
	}
	for i := range 2 {
		m.attach(i+1, linux)
		m.ask(linux, fmt.Sprintf("echo guest%d >/tmp/name; cat /tmp/name", i+1), fmt.Sprintf("\nguest%d\n", i+1))
		// Keep it busy while the other one has the console.
		m.ask(linux, "(while :; do echo x >>/tmp/count; done) &", "")
		m.detach()
	}
	m.send("ps")
	if got := m.until(prompt); strings.Count(got, "mola") != 2 {
		t.Fatal(got)
	}
	m.expect("kill 1", "")
	m.send("attach 1")
	if got := m.until(prompt); !strings.Contains(got, "no such process") {
		t.Fatal(got)
	}
	m.attach(2, linux)
	m.ask(linux, "cat /tmp/name", "\nguest2\n")
	m.ask(linux, "a=$(wc -l </tmp/count); sleep 1; test $(wc -l </tmp/count) -gt $a && echo running", "\nrunning\n")
	m.detach()
	m.expect("kill 2", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// Guests end at many points of their startup, some after a complete boot.
func TestGuestCycles(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "mola" {
		t.Skip("run make test-processes")
	}
	t.Parallel()
	m, free := bootGuests(t, linux)
	for i := range 100 {
		m.send("start mola")
		m.until(prompt)
		if i%20 == 0 {
			m.send("attach 1")
			m.until(linux)
			m.key(stopKey)
			m.until(prompt)
		} else {
			time.Sleep(time.Duration(i*3) * time.Millisecond)
			m.expect("kill 1", "")
		}
		if got := m.free(); got != free {
			t.Fatalf("cycle %d: %d KiB are free, %d before", i, got, free)
		}
	}
	m.stop()
}

func TestHostileProcess(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" {
		t.Skip("run make test-processes")
	}
	m, free := bootGuests(t, probe)
	m.send("start mola") // the victim, whose memory must not change
	m.until(prompt)
	m.attach(1, probe)
	m.ask(probe, "fill v", "filled")
	m.detach()
	for _, tc := range []struct{ cmd, want string }{
		{"peek 0x40080000", "User exception"},
		{"peek 0xffff000040080000", "User exception"},
		{"peek 0xffff800040080000", "User exception"},
		{"eat", "Out of memory"},
		{"exit 7", "Roomette exited with status 7"},
	} {
		m.send("mola")
		m.until(probe)
		m.ask(probe, "hostile", "survived")
		m.ask(prompt, tc.cmd, tc.want)
		m.attach(1, probe)
		m.ask(probe, "verify v", "changed bytes: 0\n")
		m.detach()
	}
	// A program that never enters the kernel must not stop the others.
	m.send("mola")
	m.until(probe)
	m.send("spin")
	m.detach()
	m.attach(1, probe)
	m.ask(probe, "verify v", "changed bytes: 0\n")
	m.detach()
	m.expect("kill 2", "")
	m.expect("kill 1", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// Exercise independent applications as well as the fork family in test-scale.
func TestProcessSlots(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" {
		t.Skip("run make test-processes")
	}
	m, free := bootGuests(t, probe)
	const slots = 63
	for i := range slots {
		m.send("start mola")
		if got := m.until(prompt); !strings.Contains(got, fmt.Sprintf("process %d.", i+1)) {
			t.Fatal(got)
		}
	}
	m.send("start mola")
	if got := m.until(prompt); !strings.Contains(got, "Too many processes.") {
		t.Fatal(got)
	}
	t.Logf("%d live applications used %d KiB", slots, free-m.free())
	for i := range slots {
		m.expect(fmt.Sprint("kill ", i+1), "")
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// Guests with their own address use a MAC filter slot in addition to
// a process slot. Exhaustion must leave shared networking available.
func TestGuestNetworkSlots(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-processes with NETWORK=on")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "64")
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	const private = 12
	for i := range private + 1 {
		m.expect(fmt.Sprintf("write p%d.vm network=own address=10.0.2.%d/24,10.0.2.2", i, 50+i), "")
	}
	free := m.free()
	start := func(name, want string) {
		t.Helper()
		m.send("start " + name)
		if got := m.until(prompt); !strings.Contains(got, want) {
			t.Fatalf("start %s: %s", name, got)
		}
	}
	for i := range private {
		start(fmt.Sprint("p", i), fmt.Sprintf("process %d.", i+1))
	}
	start("p12", "No private network addresses left.")
	start("mola", "process 13.")
	m.expect("kill 1", "")
	start("p12", "process 1.")
	for i := range private + 1 {
		m.expect(fmt.Sprint("kill ", i+1), "")
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// The same work takes one process as long as one process on every CPU.
func TestParallelProcesses(t *testing.T) {
	cpus, _ := strconv.Atoi(os.Getenv("TEST_CPUS"))
	if os.Getenv("TEST_GUEST") != "probe" || cpus < 2 {
		t.Skip("run make test-processes with CPUS=2 or more")
	}
	m, free := bootGuests(t, probe)
	run := func(n int) time.Duration {
		for i := range n {
			m.send("start mola")
			m.until(prompt)
			m.attach(i+1, probe)
			m.detach()
		}
		m.send("ps")
		list := m.until(prompt)
		used := map[string]bool{}
		for _, row := range regexp.MustCompile(`(?m)^\d+ +mola.* (\d+)$`).FindAllStringSubmatch(list, -1) {
			used[row[1]] = true
		}
		if len(used) != n {
			t.Fatalf("%d guests share CPUs: %s", n, list)
		}
		begin := time.Now()
		for i := range n {
			m.send(fmt.Sprint("attach ", i+1))
			m.send("work")
			m.detach()
		}
		for i := range n {
			m.send(fmt.Sprint("attach ", i+1))
			m.until("worked ")
			m.until(probe)
			m.detach()
		}
		took := time.Since(begin)
		for i := range n {
			m.expect(fmt.Sprint("kill ", i+1), "")
		}
		return took
	}
	one, all := run(1), run(cpus)
	speedup := float64(cpus) * one.Seconds() / all.Seconds()
	t.Logf("1 process: %v, %d processes: %v, speedup %.2f", one, cpus, all, speedup)
	// QEMU may emulate all CPUs of another architecture in one thread.
	if os.Getenv("TEST_ARCH") == runtime.GOARCH && speedup < float64(cpus)/2 {
		t.Errorf("speedup %.2f with %d CPUs", speedup, cpus)
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// Programs misuse their volumes and die in the middle of writing to them.
// Nobody else's data, memory or disk space changes.
func TestHostileVolumes(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" {
		t.Skip("run make test-processes")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	precious := filepath.Join(t.TempDir(), "precious")
	if err := os.WriteFile(precious, bytes.Repeat([]byte("precious"), 1<<18), 0o644); err != nil {
		t.Fatal(err)
	}
	image(t, "import", path, "keep", precious)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	free := m.free()
	m.expect("volume create v 64", "")
	m.expect("write a.vm disk=v", "")
	m.send("start a")
	m.until(prompt)
	m.attach(1, probe)
	m.ask(probe, "disk v keep", "disk survived\n")
	m.detach()
	m.send("volume rm v")
	if got := m.until(prompt); !strings.Contains(got, "error") && !strings.Contains(got, "in use") {
		t.Fatalf("removed a volume in use: %q", got)
	}
	m.expect("kill 1", "")
	m.expect("volume create w 64", "")
	m.expect("volume create s 1", "")
	m.expect("write b.vm cpus=4 disk=v disk=w disk=s", "")
	m.send("start b")
	m.until(prompt)
	m.attach(1, probe)
	for range 3 {
		m.ask(probe, "race v w s", "race over\n")
	}
	m.detach()
	m.expect("kill 1", "")
	m.expect("volume rm w", "")
	m.expect("volume rm s", "")
	for i := range 20 {
		m.send("start a")
		m.until(prompt)
		m.send("attach 1")
		m.send("scribble v")
		m.until("scribbling\n")
		m.detach()
		time.Sleep(time.Duration(i*7) * time.Millisecond)
		m.expect("kill 1", "")
		if got := m.free(); got != free {
			t.Fatalf("round %d: %d KiB are free, %d before", i, got, free)
		}
	}
	m.expect("volume rm v", "")
	m.send("volume")
	if got := m.until(prompt); strings.Contains(got, "disk   v") {
		t.Fatal(got)
	}
	m.stop()
	out := filepath.Join(t.TempDir(), "out")
	image(t, "export", path, "keep", out)
	if got, err := os.ReadFile(out); err != nil || !bytes.Equal(got, bytes.Repeat([]byte("precious"), 1<<18)) {
		t.Fatal("another volume changed")
	}
}

// An SD card may take long for a write. Only the one who writes waits.
func TestSlowDisk(t *testing.T) {
	cpus, _ := strconv.Atoi(os.Getenv("TEST_CPUS"))
	if os.Getenv("TEST_GUEST") != "probe" || cpus < 3 {
		t.Skip("run make test-processes with CPUS=3 or more")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	m := boot(t, diskArgs(path+",throttling.iops-total=40")...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	m.expect("volume create v 64", "")
	m.expect("write slow.vm disk=v", "")
	mean := func() int {
		m.attach(1, probe)
		m.send("latency")
		got := regexp.MustCompile(`mean (\d+) worst (\d+)`).FindStringSubmatch(m.until(probe))
		if got == nil {
			t.Fatal("no latency")
		}
		m.detach()
		n, _ := strconv.Atoi(got[1])
		t.Logf("a system call takes %s us, at most %s us", got[1], got[2])
		return n
	}
	m.send("start mola")
	m.until(prompt)
	mean()
	m.send("start slow")
	m.until(prompt)
	m.send("attach 2")
	m.send("scribble v")
	m.until("scribbling\n")
	m.detach()
	if n := mean(); n > 2000 {
		t.Errorf("a system call takes %d us while another process writes", n)
	}
	m.expect("volume clone v c", "")
	if n := mean(); n > 2000 {
		t.Errorf("a system call takes %d us while another process copies chunks", n)
	}
	m.expect("kill 2", "")
	m.expect("kill 1", "")
	m.stop()
}

// One process uses several CPUs, for the threads that share its memory.
func TestProcessOnSeveralCPUs(t *testing.T) {
	cpus, _ := strconv.Atoi(os.Getenv("TEST_CPUS"))
	if os.Getenv("TEST_GUEST") != "probe" || cpus < 2 {
		t.Skip("run make test-processes with CPUS=2 or more")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	free := m.free()
	m.expect("write one.vm cpus=1", "")
	m.expect(fmt.Sprint("write all.vm cpus=", cpus), "")
	took := map[string]time.Duration{}
	for _, name := range []string{"one", "all"} {
		m.send("start " + name)
		m.until(prompt)
		m.attach(1, probe)
		// Few rounds can miss that a CPU sees a new page before it is clear.
		// Another architecture is emulated, which is slow and hides that.
		rounds := "500"
		if os.Getenv("TEST_ARCH") == runtime.GOARCH {
			rounds = "5000"
		}
		m.ask(probe, "crowd "+rounds, "crowd agrees on "+map[string]string{"one": "1", "all": strconv.Itoa(cpus)}[name]+"\n")
		m.ask(probe, "hostile", "survived")
		begin := time.Now()
		m.ask(probe, "all", "worked")
		took[name] = time.Since(begin)
		m.detach()
		m.expect("kill 1", "")
	}
	speedup := float64(cpus) * took["one"].Seconds() / took["all"].Seconds()
	t.Logf("%v on one CPU, %d times the work on %d CPUs: %v, speedup %.2f", took["one"], cpus, cpus, took["all"], speedup)
	if os.Getenv("TEST_ARCH") == runtime.GOARCH && speedup < float64(cpus)/2 {
		t.Errorf("speedup %.2f with %d CPUs", speedup, cpus)
	}
	// While another process has a part of every CPU's time, the CPUs come back
	// to this one, and to pages that it has replaced meanwhile.
	m.send("start all")
	m.until(prompt)
	m.attach(1, probe)
	m.send("spinall")
	m.until("spinning")
	m.detach()
	m.send("start all")
	m.until(prompt)
	m.attach(2, probe)
	m.ask(probe, "replace", "replaced\n")
	m.detach()
	m.expect("kill 1", "")
	m.expect("kill 2", "")
	// Two such processes at a time end on all CPUs at once.
	for i := range 20 {
		for id := range 2 {
			m.send("start all")
			m.until(prompt)
			m.send(fmt.Sprint("attach ", id+1))
			m.send(map[bool]string{true: "spinall", false: "crowd 100000"}[(i+id)%2 == 0])
			m.detach()
		}
		time.Sleep(time.Duration(i*5) * time.Millisecond)
		m.expect("kill 1", "")
		m.expect("kill 2", "")
		if got := m.free(); got != free {
			t.Fatalf("round %d: %d KiB are free, %d before", i, got, free)
		}
	}
	m.stop()
}

// Linux with several CPUs runs its programs in parallel.
func TestGuestOnSeveralCPUs(t *testing.T) {
	cpus, _ := strconv.Atoi(os.Getenv("TEST_CPUS"))
	if os.Getenv("TEST_GUEST") != "mola" || cpus < 2 {
		t.Skip("run make test-processes with CPUS=2 or more")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path)
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(linux))
	m.key(stopKey)
	m.until(prompt)
	free := m.free()
	m.expect(fmt.Sprint("write smp.vm cpus=", cpus), "")
	m.send("start smp")
	m.until(prompt)
	m.attach(1, linux)
	m.ask(linux, "grep -c ^processor /proc/cpuinfo", fmt.Sprintf("\n%d\n", cpus))
	m.ask(linux, "w() { i=0; while [ $i -lt 60000 ]; do i=$((i+1)); done; }", "")
	m.ask(linux, "w; echo warm", "\nwarm\n")
	begin := time.Now()
	m.ask(linux, "w; echo one", "\none\n")
	one := time.Since(begin)
	begin = time.Now()
	m.ask(linux, strings.Repeat("w & ", cpus)+"wait; echo all", "\nall\n")
	all := time.Since(begin)
	t.Logf("%v for one program, %v for %d at once, speedup %.2f", one, all, cpus, float64(cpus)*one.Seconds()/all.Seconds())
	m.detach()
	m.expect("kill 1", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
