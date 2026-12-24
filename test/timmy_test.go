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
	hub := newRegistry(t)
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
