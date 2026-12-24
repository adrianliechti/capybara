//go:build integration

package test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A guest and its disk live on Capybara's disk. What Debian writes survives
// its own restart, a reboot of the machine and the loss of power.
func TestStorage(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" {
		t.Skip("run task test:storage")
	}
	const debian = "debian# "
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	image(t, "import-image", path, "debian", elf)
	drive := []string{"-drive", "if=none,id=d0,format=raw,file=" + path, "-device", "virtio-blk-device,drive=d0"}
	m := boot(t, drive...)
	if got := m.until(prompt); !strings.Contains(got, ", volumes 16367 MiB") {
		t.Fatal(got)
	}
	free := m.free()
	m.expect("volume create web 6144", "")
	m.expect("volume create web 1", "error: destination already exists\n")
	m.expect("volume create tiny 64", "")
	m.expect("write web.vm image=debian disk=web disk=tiny memory=256", "")
	m.expect("write thief.vm image=debian disk=web", "")
	m.expect("write bad.vm image=none", "")
	for _, tc := range []struct{ name, want string }{
		{"bad", "Unable to load the image"}, {"nobody", "no file nobody.vm"}, {"web.vm", "no file"},
	} {
		m.send("start " + tc.name)
		if got := m.until(prompt); !strings.Contains(got, tc.want) {
			t.Fatalf("start %s: %q", tc.name, got)
		}
	}
	if got := m.free(); got != free {
		t.Fatalf("%d KiB are free after failed starts, %d before", got, free)
	}
	start := func() {
		t.Helper()
		m.send("start web")
		if got := m.until(prompt); !strings.Contains(got, "Started process 1.") {
			t.Fatal(got)
		}
		m.send("attach 1")
		m.until(debian)
	}
	start()
	m.ask(debian, "echo kept > /root/note; mkdir -p /srv/data; cp /bin/bash /srv/data/; sha256sum /srv/data/bash | cut -c1-64 > /srv/sum", "")
	m.ask(debian, "echo raw-disk | dd of=/dev/vdc conv=fsync 2>/dev/null; blockdev --getsize64 /dev/vdc", "67108864")
	m.detach()
	for _, tc := range []struct{ cmd, want string }{
		{"volume rm web", "error: volume is in use\n"},
		{"start thief", "A disk of the configuration is in use.\n"},
	} {
		m.expect(tc.cmd, tc.want)
	}
	m.send("ps")
	t.Log(m.until(prompt))
	m.attach(1, debian)
	m.send("exit") // unmounts
	m.until(prompt)

	check := func() {
		t.Helper()
		m.ask(debian, "cat /root/note", "\nkept\n")
		m.ask(debian, "test $(sha256sum /srv/data/bash | cut -c1-64) = $(cat /srv/sum) && echo intact", "\nintact\n")
		m.ask(debian, "head -c 8 /dev/vdc; echo", "raw-disk")
	}
	start()
	check()
	m.ask(debian, "echo synced > /root/power; sync", "")
	// The guest and then the machine end without any shutdown.
	if err := m.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	m.cmd.Wait()
	if got := image(t, "volumes", path); !strings.Contains(got, "disk   web") {
		t.Fatal(got)
	}
	m = boot(t, drive...)
	m.until(prompt)
	m.expect("write web.vm image=debian disk=web disk=tiny autostart=on", "")
	m.send("reboot")
	if got := m.until(prompt); !strings.Contains(got, "web: Started process 1.") {
		t.Fatal(got)
	}
	m.send("attach 1")
	m.until(debian)
	check()
	m.ask(debian, "cat /root/power", "\nsynced\n")
	m.key(stopKey)
	m.until(prompt)
	m.expect("volume rm web", "")
	m.expect("volume rm tiny", "")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
