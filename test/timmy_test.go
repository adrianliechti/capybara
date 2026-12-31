//go:build integration

package test

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const box = "box# "

// Containers of images from a registry, with a volume and without one.
func TestTimmy(t *testing.T) {
	hub := newRegistry(t)
	arch := os.Getenv("TEST_ARCH")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	// An empty first block does not mean a volume is unused.
	raw := filepath.Join(t.TempDir(), "raw")
	if err := os.WriteFile(raw, append(make([]byte, 4096), "keep me"...), 0600); err != nil {
		t.Fatal(err)
	}
	image(t, "import", path, "used", raw)
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:80", port), 1))
	m := boot(t, diskArgs(path)...)
	checkKernel(t, m.until(prompt))
	m.send("help")
	if got := m.until(prompt); !strings.Contains(got, "\n  mola ") || !strings.Contains(got, "\n  timmy ") {
		t.Fatal(got)
	}
	free := m.free()
	enter := func(name string) string {
		t.Helper()
		m.send("start " + name)
		m.until("Started process 1.\n" + prompt)
		m.send("attach 1")
		return m.until(box)
	}
	fails := func(name, want string) {
		t.Helper()
		m.send("start " + name)
		m.until("Roomette exited with status 1\n")
		m.until(prompt)
		m.send("log " + name)
		if got := m.until(prompt); !strings.Contains(got, want) {
			t.Fatalf("no %q in %s", want, got)
		}
	}

	m.expect("volume create box 4096", "")
	m.expect("write box.vm run="+hub.at+"box disk=box env=COLOR=red restart=on", "")
	begin := time.Now()
	if got := enter("box"); !strings.Contains(got, "Downloading "+hub.at+"box:latest\n") {
		t.Fatal(got)
	}
	t.Logf("the first start took %v", time.Since(begin))
	m.ask(box, "uname -m; tty", map[string]string{"arm64": "\naarch64\n", "amd64": "\nx86_64\n"}[arch]+"/dev/pts/0\n")
	m.ask(box, "id; pwd; hostname; echo $COLOR $$", "\nuid=0(root) gid=0(root)\n/srv\nbox\nred 1\n")
	m.ask(box, "cat /etc/hosts", "\n127.0.1.1 box\n")
	m.ask(box, "cat /etc/motd /etc/same; ls /etc/old", "\nsecond\nsecond\nls: /etc/old: No such file or directory\n")
	m.ask(box, "stat -c %u:%g:%a note; stat -c %h /etc/same", "\n1000:50:600\n2\n")
	m.ask(box, "echo x 2>/dev/null >/proc/sysrq-trigger || echo refused", "refused")
	checkContainerNetwork(t, m)
	m.ask(box, "echo kept >mine; sync", "")

	// It starts again by itself, now without the registry.
	served := hub.served.Load()
	m.send("exit 3")
	if got := m.until("box starts again in 1 s, after an error.\n"); !strings.Contains(got, "\nthe container ended with status 3\nRoomette exited with status 1\n") {
		t.Fatal(got)
	}
	m.until("box runs again as process 1.\n" + prompt)
	begin = time.Now()
	m.send("attach 1") // which repeats what the last one said
	m.send("echo it is ba''ck")
	m.until("it is back\n" + box)
	t.Logf("another start took %v", time.Since(begin))
	m.ask(box, "cat mine /etc/motd", "\nkept\nsecond\n")
	// Roomette translates a shell that waits for input, and runs one that
	// computes directly.
	m.ask(box, "i=0; while [ $i -lt 200000 ]; do i=$((i+1)); done; echo count $i", "\ncount 200000\n")
	m.send("exit")
	exit := m.until("Roomette exited with status 0\n")
	exit += m.until(prompt)
	if strings.Contains(exit, arch+" shadow MMU: runs=") != (os.Getenv("TEST_MMU") == "shadow") {
		t.Fatalf("unexpected guest execution path: %s", exit)
	}
	if n := hub.served.Load(); n != served {
		t.Fatalf("%d requests for an image that is there", n-served)
	}

	// The volume keeps its container.
	m.expect("write used.vm run="+hub.at+"box disk=used", "")
	fails("used", "refusing to format a volume with data")
	m.expect("write wrong.vm run="+hub.at+"box mount=box:/keep", "")
	fails("wrong", "not a Timmy named volume")
	m.expect("write other.vm run="+hub.at+"web disk=box", "")
	fails("other", "the volume has a container of "+hub.at+"box:latest, use another one for "+hub.at+"web:latest\n")
	m.expect("write same.vm guest=timmy disk=box", "")
	enter("same")
	m.ask(box, "cat mine; hostname", "\nkept\nsame\n")
	m.send("exit")
	m.until(prompt)

	// Nothing stays of an image that did not arrive as it should.
	m.expect("volume create web 4096", "")
	m.expect("write web.vm run="+hub.at+"web disk=web forward=80:8080", "")
	hub.damage(true)
	fails("web", hub.at+"web:latest: ")
	hub.damage(false)
	m.expect("write none.vm run="+hub.at+"none", "")
	fails("none", "404 Not Found")
	m.expect("write bad.vm run="+hub.at+"box arg=/bin/nothing", "")
	fails("bad", "`/bin/nothing`")
	m.send("start web")
	m.until("Started process 1.\n" + prompt)
	for i := 0; ; i++ {
		got := "nothing"
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
			c.SetDeadline(time.Now().Add(5 * time.Second))
			b, _ := io.ReadAll(c)
			got = string(b)
			c.Close()
		}
		if got == "second\n" {
			break
		}
		if i == 100 {
			t.Fatalf("the container serves %q", got)
		}
		time.Sleep(200 * time.Millisecond)
	}
	m.send("log web")
	if got := m.until(prompt); !strings.Contains(got, "\nuid=1000(www) gid=50(staff) groups=51(log)\n") {
		t.Fatal(got)
	}
	m.expect("kill 1", "")

	// Without a volume, everything is new again.
	m.expect("write ram.vm run="+hub.at+"box", "")
	for range 2 {
		enter("ram")
		m.ask(box, "ls mine; echo $COLOR; touch mine", "\nls: mine: No such file or directory\ngreen\n")
		m.send("exit")
		m.until(prompt)
	}
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

func checkContainerNetwork(t *testing.T, m *machine) {
	t.Helper()
	server := newHostPage(t)
	m.ask(box, "wget -qO- "+server, "\nserved by the host\n")
}

// An image that is larger than the memory ends the guest and says why. It has
// one line about the files, and not one for each.
func TestTimmyTooBig(t *testing.T) {
	hub := newRegistry(t, "big")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	for _, memory := range []int{128, 256, 400} {
		name := fmt.Sprint("big", memory)
		m.expect(fmt.Sprintf("write %s.vm run=%sbig memory=%d", name, hub.at, memory), "")
		begin := time.Now()
		m.send("start " + name)
		m.until("Roomette exited with status 1\n")
		m.until(prompt)
		t.Logf("%d MiB were full after %v", memory, time.Since(begin))
		m.send("log " + name)
		got := m.until(prompt)
		if !strings.Contains(got, "big:latest does not fit, it needs a volume or more memory\n") || strings.Count(got, "\ntar: ") != 1 {
			t.Fatal(got)
		}
	}
	m.expect("volume create big 4096", "")
	m.expect("write big.vm run="+hub.at+"big disk=big", "")
	m.send("start big")
	m.until("Started process 1.\n" + prompt)
	m.send("attach 1")
	m.until(box)
	m.ask(box, "stat -c %s 0 399", "\n1048576\n1048576\n")
	m.send("exit")
	m.until("Roomette exited with status 0\n")
	m.until(prompt)
	m.stop()
}

// A command creates a temporary container. Only its explicitly mounted
// directories survive, even when a different image mounts the volumes.
func TestTimmyRun(t *testing.T) {
	hub := newRegistry(t)
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free := m.free()
	m.ask(prompt, "timmy", "timmy run [OPTIONS] IMAGE")
	m.ask(prompt, "start timmy", "timmy run [OPTIONS] IMAGE")
	m.ask(prompt, "timmy run -it", "needs an image")
	m.ask(prompt, "timmy run --no-such-flag foo", "unknown option")
	m.ask(prompt, "timmy run -v usb:/a foo", "named volume")
	if hub.served.Load() != 0 || m.free() != free {
		t.Fatal("help or an invalid command started a container")
	}

	m.expect("timmy volume create logs 8192", "")
	m.send("timmy run --rm --name first -it -v data:/srv -v logs:/logs:nocopy -e 'COLOR=sea green' " + hub.at + "box")
	if got := m.until(box); !strings.Contains(got, "Downloading "+hub.at+"box:latest") {
		t.Fatal(got)
	}
	m.ask(box, "tty; busybox stty size; hostname; echo \"$COLOR\"; cat note", "\n/dev/pts/0\n24 80\nfirst\nsea green\nmine\n")
	m.ask(box, "echo saved >note; echo message >/logs/file; touch /temporary; sync", "")
	m.detach()
	m.expect("timmy volume rm data", "error: volume is in use\n")
	m.expect("timmy run -v data:/srv "+hub.at+"box", "A disk of the configuration is in use.\n")
	m.attach(1, box)
	m.send("exit")
	m.until("Roomette exited with status 0\n")
	m.until(prompt)
	m.ask(prompt, "timmy volume ls", "data")
	m.send("ls")
	if got := m.until(prompt); strings.Contains(got, ".vm") {
		t.Fatal(got)
	}
	m.send("timmy run -v logs:/old --mount type=volume,src=data,dst=/other,readonly " + hub.at + "reader sh -c 'cat /old/file /other/note; touch /other/fail || echo readonly; test ! -f /temporary && echo fresh'")
	if got := m.until(prompt); !strings.Contains(got, "\nmessage\nsaved\n") || !strings.Contains(got, "\nreadonly\nfresh\n") || !strings.Contains(got, "Roomette exited with status 0") {
		t.Fatal(got)
	}

	m.expect("write saved.vm run="+hub.at+"box mount=data:/keep", "")
	m.expect("timmy run --name saved "+hub.at+"box", "That name is already in use. Choose another with --name.\n")
	m.send("start saved")
	m.until("Started process 1.\n" + prompt)
	m.send("attach 1")
	m.until(box)
	m.ask(box, "cat /keep/note", "\nsaved\n")
	m.send("exit")
	m.until(prompt)

	m.send("timmy run -dit --name detached -v data:/keep " + hub.at + "box")
	m.until("Detached process 1 (detached).\n" + prompt)
	m.send("attach 1")
	m.until(box)
	m.ask(box, "cat /keep/note", "\nsaved\n")
	m.send("exit")
	m.until(prompt)
	m.expect("timmy volume rm logs", "")
	if got := m.free(); got != free {
		t.Fatalf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}

// A commit for another file must never publish an append's length ahead
// of its data. Cover both the disk mounted by Roomette and the next one,
// which Timmy mounts itself. The unsynced append may be lost.
func TestTimmyAppendRecovery(t *testing.T) {
	hub := newRegistry(t)
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	start := func() *machine {
		t.Helper()
		m := boot(t, diskArgs(path)...)
		m.until(prompt)
		m.send("timmy run -it -v first:/a -v second:/b " + hub.at + "box")
		m.until(box)
		return m
	}
	m := start()
	m.ask(box, "echo first >/a/log && echo first >/b/log && sync && echo ready", "\nready\n")
	m.ask(box, "for d in /a /b; do echo second >>$d/log && "+
		"echo done | busybox dd of=$d/other conv=fsync || break; echo $d-flushed; done", "\n/b-flushed\n")
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.cmd.Wait()
	image(t, "check", path)
	m = start()
	for _, dir := range []string{"/a", "/b"} {
		m.ask(box, "cat "+dir+"/other", "\ndone\n")
		m.send("echo start; cat " + dir + "/log; echo end")
		got := m.until(box)
		_, data, ok := strings.Cut(got, "\nstart\n")
		if !ok || data != "first\nend\n"+box && data != "first\nsecond\nend\n"+box {
			t.Errorf("bad file after abrupt stop on %s: %q", dir, got)
		}
	}
	m.send("exit")
	m.until("Roomette exited with status 0\n")
	m.until(prompt)
	m.stop()
}

// The remote shell starts the same temporary guests as the local console.
// It only takes over the terminal for a foreground run.
func TestTimmyConsole(t *testing.T) {
	hub := newRegistry(t)
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	port := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", port), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	r := newHost(t, port)
	r.login(findPrint(m.choose(secret)))
	run := func(stdin, line string) string {
		t.Helper()
		out, err := r.command(line, stdin)
		if err != nil {
			t.Fatalf("ssh %q: %v, %s", line, err, out)
		}
		return out
	}
	empty := r.run("guests")
	if len(strings.Split(strings.TrimSpace(empty), "\n")) != 1 || !strings.Contains(empty, "NAME") {
		t.Fatal(empty)
	}
	const announce = "Ctrl-T returns to this shell."
	out := run("timmy\ntimmy run --name interactive -it -e COLOR='bright red' "+hub.at+"box\n\x14timmy run -dit --name background "+hub.at+"box\nexit\n", "")
	if !strings.Contains(out, "timmy run [OPTIONS] IMAGE") || strings.Count(out, announce) != 1 || !strings.Contains(out, "Detached process") {
		t.Fatal(out)
	}
	if got := r.run("guests"); !strings.Contains(got, "interactive ") || !strings.Contains(got, "background ") {
		t.Fatal(got)
	}
	for attempt := 0; ; attempt++ {
		out = run("echo seen-$COLOR\n", "attach interactive")
		if strings.Contains(out, "seen-bright red") {
			break
		}
		if attempt == 20 {
			t.Fatalf("interactive: %s", out)
		}
	}
	r.run("kill interactive")
	r.run("kill background")
	if got := r.run("guests"); got != empty {
		t.Fatalf("after stop: %s", got)
	}
	// The run may end between console reads. Its last line must arrive
	// exactly once, also when the client already reached the end of stdin.
	out = run("timmy run --name short "+hub.at+"box sh -c 'echo result-$((40+2))'\n", "")
	if strings.Count(out, "result-42") != 1 || strings.Contains(out, "does not run") {
		t.Fatal(out)
	}
	out = r.run("timmy run --name oneoff -e 'COLOR=blue sky' " + hub.at + "box sh -c 'echo \"$COLOR\"; echo \"it'\\''s done\"'")
	if !strings.Contains(out, "Started process") {
		t.Fatal(out)
	}
	for attempt := 0; ; attempt++ {
		out = r.run("log oneoff")
		if strings.Contains(out, "blue sky\nit's done\n") {
			break
		}
		if attempt == 100 {
			t.Fatalf("batch: %s", out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	m.stop()
}

// The host can publish TCP and UDP on the same number. A second TCP
// publication must fail before the guest downloads anything.
func TestTimmyPublish(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	tcp := freePort(t)
	socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp := socket.LocalAddr().(*net.UDPAddr).Port
	socket.Close()
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8080,hostfwd=udp:127.0.0.1:%d-:8080", tcp, udp)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.send("timmy run --name echo -p 8080:8888/tcp -p 0.0.0.0:8080:9090/udp " + hub.at + "echo")
	m.until("echo service ready")
	m.detach()
	m.expect("timmy port echo", "8888/tcp -> 0.0.0.0:8080\n9090/udp -> 0.0.0.0:8080\n")
	m.expect("timmy run -d -p 8080:80 "+hub.at+"web", "A published port is already in use.\n")
	c, err := net.DialTimeout("tcp4", fmt.Sprint("127.0.0.1:", tcp), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	c.Close()
	if err != nil || string(b) != "tcp reply\n" {
		t.Fatalf("tcp: %q, %v", b, err)
	}
	c, err = net.Dial("udp4", fmt.Sprint("127.0.0.1:", udp))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var got [100]byte
	for i := 0; ; i++ {
		c.SetDeadline(time.Now().Add(time.Second))
		c.Write([]byte("hello over udp"))
		if n, err := c.Read(got[:]); err == nil && string(got[:n]) == "hello over udp" {
			break
		}
		if i == 3 {
			m.send("log echo")
			t.Fatal(m.until(prompt))
		}
	}
	m.expect("kill echo", "")
	m.stop()
}

// A bind presents real WFS2 files. It has no copy-up and does not format
// anything. Mix a named disk, directory and single file in the same run.
func TestTimmyBind(t *testing.T) {
	hub := newRegistry(t)
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "8192")
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.expect("mkdir site", "")
	m.expect("write site/index public", "")
	m.expect("write config private", "")
	m.ask(prompt, "timmy run -v /missing:/data "+hub.at+"box", "existing file")
	m.ask(prompt, "timmy run -v /password:/data "+hub.at+"box", "existing file")
	m.send("timmy run -it -v ./site:/www -v data:/srv -v /config:/config:ro " + hub.at + "box")
	m.until(box)
	m.ask(box, "cat /www/index; echo; cat /config; echo; cat /srv/note", "\npublic\nprivate\nmine\n")
	m.ask(box, "echo nope >/config || echo protected", "protected")
	m.ask(box, "busybox mkdir /www/sub; echo guest >/www/sub/message; sync", "")
	m.detach()
	m.expect("cat site/sub/message", "guest\n")
	m.expect("cat config", "private\n")
	m.expect("write site/index updated", "")
	m.attach(1, box)
	m.ask(box, "cat /www/index; echo", "\nupdated\n")
	m.ask(box, "echo replaced >/www/temp && busybox mv -f /www/temp /www/index && cat /www/index", "\nreplaced\n")
	m.detach()
	m.expect("cat site/index", "replaced\n")
	m.expect("cat site/temp", "error: file not found\n")
	m.attach(1, box)
	m.send("exit")
	m.until("Roomette exited with status 0\n")
	m.until(prompt)
	m.stop()
}
