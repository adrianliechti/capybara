//go:build integration

package test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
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

// export writes a sparse local copy and checks the stream through its checksum.
func (h *sshHost) export(name, path string, size int64) {
	h.t.Helper()
	f, err := os.Create(path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	var packed bytes.Buffer
	if err := h.exec("volume export "+name+" --gzip", nil, &packed); err != nil {
		h.t.Fatal(err)
	}
	z, err := gzip.NewReader(&packed)
	if err != nil {
		h.t.Fatal(err)
	}
	defer z.Close()
	var b, zero [256 << 10]byte
	for at := int64(0); at < size; at += int64(len(b)) {
		if _, err := io.ReadFull(z, b[:]); err != nil {
			h.t.Fatal(err)
		}
		if b != zero {
			if _, err := f.WriteAt(b[:], at); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	if n, err := z.Read(b[:]); n != 0 || err != io.EOF {
		h.t.Fatalf("extra or corrupt data: %d bytes, %v", n, err)
	}
	if err := f.Truncate(size); err != nil {
		h.t.Fatal(err)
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
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.img")
	image(t, "create", path, "16384")
	image(t, "import-image", path, "mola", elf)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free, space := m.free(), m.space()
	r := newHost(t, port)
	r.login(findPrint(m.choose(secret)))
	start := func(name string) int {
		t.Helper()
		m.send("start " + name)
		got := regexp.MustCompile(`Started process (\d+)\.`).FindStringSubmatch(m.until(prompt))
		if got == nil {
			t.Fatal(name, " did not start")
		}
		id, _ := strconv.Atoi(got[1])
		m.send(fmt.Sprint("attach ", id))
		m.until(linux)
		return id
	}
	ask := func(cmd string) string { // of less than a line, which Bash would redraw
		t.Helper()
		m.send(cmd)
		got := strings.TrimSuffix(m.until(linux), linux)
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
	m.expect("write web.vm image=mola disk=web memory=200", "")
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
	r.run("volume clone web backup")
	t.Logf("the clone took %v", time.Since(begin))
	r.run("volume clone backup still")
	m.send("volume")
	if got := m.until(prompt); strings.Count(got, " of it shared\n") != 3 {
		t.Fatal(got)
	} else {
		t.Log(got)
	}
	exported := filepath.Join(dir, "exported")
	begin = time.Now()
	r.export("backup", exported, 4<<30)
	t.Logf("the export of 4 GiB took %v", time.Since(begin))
	m.attach(web, linux)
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
	m.expect("write copy.vm image=mola disk=backup memory=200", "")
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
	r.run("volume clone backup second")
	m.attach(web, linux)
	if got := ask("ls /srv"); strings.Contains(got, "who") {
		t.Fatal(got)
	}
	m.detach()
	for _, id := range []int{web, copied} {
		m.expect(fmt.Sprint("kill ", id), "")
	}
	m.expect("volume rm backup", "")
	m.expect("write copy.vm image=mola disk=second memory=200", "")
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
	m.expect("ssh off", "SSH and SFTP are off. Start them with ssh on.\n")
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
	if os.Getenv("TEST_GUEST") != "mola" {
		t.Skip("run make test-processes")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "64") // 55 chunks, one for the map of the files
	raw := filepath.Join(t.TempDir(), "raw")
	if err := os.WriteFile(raw, bytes.Repeat([]byte("raw"), 32<<20/3+1)[:32<<20], 0o600); err != nil {
		t.Fatal(err)
	}
	image(t, "import", path, "v", raw) // Debian leaves alone what is not empty
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(linux))
	m.key(stopKey)
	m.until(prompt)
	m.expect("write v.vm disk=v", "")
	m.expect("write w.vm disk=w", "")
	run := func(name string, commands ...string) string {
		t.Helper()
		m.send("start " + name)
		m.until(prompt)
		m.send("attach 1")
		m.until(linux)
		got := ""
		for _, cmd := range commands { // of less than a line, which Bash would redraw
			m.send(cmd)
			got += m.until(linux)
		}
		m.key(stopKey)
		m.until(prompt)
		return got
	}
	hash := regexp.MustCompile(`[0-9a-f]{64}`)
	const sum = "sha256sum /dev/vdb"
	old := hash.FindString(run("v", "dd if=/dev/urandom of=/dev/vdb bs=1M count=32 conv=fsync", sum))
	if old == "" || m.space() != 54-33 {
		t.Fatal(old, m.space())
	}
	m.expect("volume clone v w", "")
	got := run("v", "dd </dev/urandom of=/dev/vdb bs=1M count=32 oflag=direct; echo status $?", "dd if=/dev/vdb of=/dev/null bs=1M && echo readable")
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
	if got := run("v", "dd </dev/urandom of=/dev/vdb bs=1M count=32 oflag=direct; echo status $?"); !strings.Contains(got, "status 0") {
		t.Fatal(got)
	}
	if n := m.space(); n != 54-33 {
		t.Fatal(n, " MiB are free")
	}
	m.stop()
}
