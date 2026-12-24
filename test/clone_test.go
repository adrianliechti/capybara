//go:build integration

package test

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// space returns the MiB that no volume uses.
func (m *machine) space() int {
	m.t.Helper()
	m.send("volume")
	got := m.until(prompt)
	match := regexp.MustCompile(`free   (\d+) of`).FindStringSubmatch(got)
	if match == nil {
		m.t.Fatalf("volume: %q", got)
	}
	n, _ := strconv.Atoi(match[1])
	return n
}

// service starts the management service, whose port is forwarded, and returns
// a function that runs capy.
func service(t *testing.T, m *machine, port int) func(args ...string) string {
	t.Helper()
	capy := filepath.Join(t.TempDir(), "capy")
	if out, err := exec.Command("go", "build", "-o", capy, "../cmd/capy").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m.send("api on")
	m.until(prompt)
	env := ""
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), capy, args...)
		cmd.Env = append(os.Environ(), "CAPYBARA="+env)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for i := 0; ; i++ {
		m.send("api")
		if match := regexp.MustCompile(`CAPYBARA=https://[0-9.]+:8443(#\S+)`).FindStringSubmatch(m.until(prompt)); match != nil {
			env = fmt.Sprintf("https://127.0.0.1:%d%s", port, match[1])
			if _, err := run("guests"); err == nil {
				break
			}
		}
		if i == 100 {
			t.Fatal("the service did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("capy %v: %v, %s", args, err, out)
		}
		return out
	}
}

func sameFiles(t *testing.T, a, b string) {
	t.Helper()
	x, err := os.Open(a)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	y, err := os.Open(b)
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	p, q := make([]byte, 1<<20), make([]byte, 1<<20)
	for at := 0; ; at++ {
		n, err := io.ReadFull(x, p)
		k, _ := io.ReadFull(y, q)
		if !bytes.Equal(p[:n], q[:k]) {
			t.Fatalf("%s and %s differ in MiB %d", a, b, at)
		}
		if err != nil {
			return
		}
	}
}

// The backup of a guest that goes on meanwhile: clone its volume, export the
// clone and remove it. The clone also starts, next to the guest.
func TestClones(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-storage")
	}
	const debian = "debian# "
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.img")
	image(t, "create", path, "16384")
	image(t, "import-image", path, "debian", elf)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free, space := m.free(), m.space()
	do := service(t, m, port)
	start := func(name string) int {
		t.Helper()
		m.send("start " + name)
		got := regexp.MustCompile(`Started process (\d+)\.`).FindStringSubmatch(m.until(prompt))
		if got == nil {
			t.Fatal(name, " did not start")
		}
		id, _ := strconv.Atoi(got[1])
		m.send(fmt.Sprint("attach ", id))
		m.until(debian)
		return id
	}
	ask := func(cmd string) string { // of less than a line, which Bash would redraw
		t.Helper()
		m.send(cmd)
		got := strings.TrimSuffix(m.until(debian), debian)
		return strings.TrimSpace(got[strings.Index(got, "\n")+1:])
	}
	lines := func() int {
		t.Helper()
		n, err := strconv.Atoi(ask("wc -l </srv/log"))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	speed := func(what string) {
		t.Helper()
		got := regexp.MustCompile(`copied, .*`).FindAllString(ask("bash /srv/fill"), -1)
		if got == nil {
			t.Fatal("dd failed")
		}
		t.Logf("%s: %s", what, got[len(got)-1])
	}

	m.expect("volume create web 4096", "")
	m.expect("write web.vm image=debian disk=web memory=200", "")
	web := start("web")
	ask("echo 'i=0; while :; do i=$((i+1)); echo $i >>/srv/log' >/srv/loop")
	ask("echo 'sync /srv/log; done' >>/srv/loop; sync")
	ask("bash /srv/loop &")
	// On a slow emulator, the progress tells that nothing hangs.
	ask("echo 'dd if=/dev/urandom of=/srv/big bs=1M count=32 conv=notrunc \\' >/srv/fill")
	ask("echo 'oflag=direct status=progress' >>/srv/fill; sync")
	speed("32 MiB in new space")
	speed("the same in place")
	ask("sha256sum /srv/big >/srv/sum; sync")
	before := lines()
	m.detach()

	begin := time.Now()
	do("run", "volume clone web backup")
	t.Logf("the clone took %v", time.Since(begin))
	do("run", "volume clone backup still")
	m.send("volume")
	if got := m.until(prompt); strings.Count(got, " of it shared\n") != 3 {
		t.Fatal(got)
	} else {
		t.Log(got)
	}
	exported := filepath.Join(dir, "exported")
	begin = time.Now()
	do("export", "backup", exported)
	t.Logf("the export of 4 GiB took %v", time.Since(begin))
	m.attach(web, debian)
	after := lines()
	if after <= before {
		t.Fatalf("the guest stood still, %d and %d", before, after)
	}
	speed("the same after a clone")
	speed("and once more")
	if got := ask("sha256sum -c /srv/sum 2>&1"); !strings.Contains(got, "FAILED") {
		t.Fatal(got)
	}
	m.detach()

	// The clone has all that the guest flushed before, and an order of writes
	// that the guest once had.
	m.expect("write copy.vm image=debian disk=backup memory=200", "")
	copied := start("copy")
	if got := ask("sha256sum -c /srv/sum 2>&1"); !strings.Contains(got, "/srv/big: OK") {
		t.Fatal(got)
	}
	if n := lines(); n < before || n > after {
		t.Fatalf("the clone has %d lines, the guest had %d before and %d after", n, before, after)
	}
	if got := ask("seq $(wc -l </srv/log) | cmp - /srv/log && echo same"); got != "same" {
		t.Fatal(got)
	}
	ask("echo copy >/srv/who; sync")
	m.detach()

	// Another generation, while both run. The one between goes away.
	do("run", "volume clone backup second")
	m.attach(web, debian)
	if got := ask("ls /srv"); strings.Contains(got, "who") {
		t.Fatal(got)
	}
	m.detach()
	for _, id := range []int{web, copied} {
		m.expect(fmt.Sprint("kill ", id), "")
	}
	m.expect("volume rm backup", "")
	m.expect("write copy.vm image=debian disk=second memory=200", "")
	copied = start("copy")
	if got := ask("cat /srv/who; sha256sum -c /srv/sum"); got != "copy\n/srv/big: OK" {
		t.Fatal(got)
	}
	m.key(stopKey)
	m.until(prompt)
	web = start("web")
	if n := lines(); n < after {
		t.Fatalf("%d lines, %d before", n, after)
	}
	m.key(stopKey)
	m.until(prompt)
	m.expect("volume rm web", "")
	m.expect("volume rm second", "")
	m.expect("volume clone still last", "")
	m.expect("volume rm still", "")
	m.stop()
	out := filepath.Join(dir, "out")
	image(t, "export", path, "last", out)
	sameFiles(t, exported, out)

	m = boot(t, diskArgs(path)...)
	m.until(prompt)
	m.expect("volume rm last", "")
	if got := m.space(); got != space {
		t.Errorf("%d MiB are free, %d before", got, space)
	}
	m.expect("api off", "The management service is off. Start it with api on.\n")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// Volumes get cloned and removed under programs that use them, and that end
// at any time.
func TestCloneInUse(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "probe" {
		t.Skip("run make test-processes")
	}
	const probe = "probe> "
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(probe))
	m.key(stopKey)
	m.until(prompt)
	free, space := m.free(), m.space()
	for name, size := range map[string]int{"v": 64, "w": 64, "s": 1} {
		m.expect(fmt.Sprintf("volume create %s %d", name, size), "")
	}
	m.expect("write b.vm cpus=4 disk=v disk=w disk=s", "")
	m.expect("write c.vm cpus=4 disk=vc disk=wc disk=sc", "")
	begin := func(id, round int, volumes string) {
		t.Helper()
		m.attach(id, probe)
		m.send("race " + volumes)
		m.send(fmt.Sprint("echo end-", round))
		m.detach()
	}
	ended := func(name string, round int) bool {
		t.Helper()
		m.send("log " + name)
		got := m.until(prompt)
		if strings.Contains(got, "FAIL") {
			t.Fatal(got)
		}
		return strings.Contains(got, fmt.Sprint("end-", round, "\n"))
	}
	m.send("start b")
	m.until(prompt)
	clones := 0
	for i := range 2 {
		begin(1, i, "v w s")
		// Another program has the clones and changes the same chunks.
		for _, name := range []string{"v", "w", "s"} {
			m.expect(fmt.Sprintf("volume clone %s %sc", name, name), "")
		}
		m.send("start c")
		m.until(prompt)
		begin(2, i, "vc wc sc")
		for !ended("b", i) || !ended("c", i) {
			for _, name := range []string{"v x1", "vc x2", "x2 x3", "w x4"} {
				m.expect("volume clone "+name, "")
				clones++
			}
			for n := range 4 {
				m.expect(fmt.Sprint("volume rm x", n+1), "")
			}
		}
		m.expect("kill 2", "")
		for _, name := range []string{"vc", "wc", "sc"} {
			m.expect("volume rm "+name, "")
		}
	}
	t.Logf("%d clones during 4 races", clones)
	m.expect("kill 1", "")
	m.expect("write a.vm disk=v", "")
	for i := range 20 {
		m.send("start a")
		m.until(prompt)
		m.send("attach 1")
		m.send("scribble v")
		m.until("scribbling\n")
		m.detach()
		time.Sleep(time.Duration(i*5) * time.Millisecond)
		m.expect("volume clone v c", "")
		m.expect("kill 1", "")
		m.expect("volume rm "+[]string{"c", "v"}[i%2], "")
		if i%2 == 1 {
			m.expect("volume clone c v", "")
			m.expect("volume rm c", "")
		}
		if got := m.free(); got != free {
			t.Fatalf("round %d: %d KiB are free, %d before", i, got, free)
		}
	}
	for _, name := range []string{"v", "w", "s"} {
		m.expect("volume rm "+name, "")
	}
	if got := m.space(); got != space {
		t.Errorf("%d MiB are free, %d before", got, space)
	}
	m.stop()
}

// A guest gets an I/O error for a write that needs space when there is none.
// Nothing else happens to it or to the clone.
func TestCloneOnFullDisk(t *testing.T) {
	if os.Getenv("TEST_GUEST") != "roomette" {
		t.Skip("run make test-processes")
	}
	const linux = "linux# "
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "64") // 55 chunks, one for the map of the files
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(linux))
	m.key(stopKey)
	m.until(prompt)
	m.expect("volume create v 32", "")
	m.expect("write v.vm disk=v", "")
	m.expect("write w.vm disk=w", "")
	run := func(name string, commands ...string) string {
		t.Helper()
		m.send("start " + name)
		m.until(prompt)
		m.send("attach 1")
		m.until(linux)
		got := ""
		for _, cmd := range commands {
			m.send(cmd)
			got += m.until(linux)
		}
		m.key(stopKey)
		m.until(prompt)
		return got
	}
	hash := regexp.MustCompile(`[0-9a-f]{64}`)
	const sum = "sha256sum /dev/vda"
	old := hash.FindString(run("v", "dd if=/dev/urandom of=/dev/vda bs=1M count=32 conv=fsync", sum))
	if old == "" || m.space() != 54-33 {
		t.Fatal(old, m.space())
	}
	m.expect("volume clone v w", "")
	got := run("v", "dd if=/dev/urandom of=/dev/vda bs=1M count=32 oflag=direct; echo status $?", "dd if=/dev/vda of=/dev/null bs=1M && echo readable")
	if !strings.Contains(got, "status 1") || !strings.Contains(got, "I/O error") || !strings.Contains(got, "\nreadable") {
		t.Fatal(got)
	}
	if n := m.space(); n != 0 {
		t.Fatal(n, " MiB are free")
	}
	m.expect("volume clone v x", "error: disk full\n")
	if got := hash.FindString(run("w", sum)); got != old {
		t.Fatalf("the clone changed from %s to %s", old, got)
	}
	m.expect("volume rm w", "")
	if got := run("v", "dd if=/dev/urandom of=/dev/vda bs=1M count=32 oflag=direct; echo status $?"); !strings.Contains(got, "status 0") {
		t.Fatal(got)
	}
	if n := m.space(); n != 54-33 {
		t.Fatal(n, " MiB are free")
	}
	m.stop()
}
