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

func putFile(t *testing.T, disk, name, text string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	image(t, "put", disk, file, name)
}

func waitCommand(t *testing.T, m *machine, cmd, want string) string {
	t.Helper()
	timeout := time.Now().Add(time.Minute)
	if os.Getenv("TEST_ARCH") == "amd64" {
		timeout = timeout.Add(3 * time.Minute)
	}
	var out string
	for time.Now().Before(timeout) {
		m.send(cmd)
		// A process exit redraws the prompt even while a different
		// terminal owns the guest. Wait for this command's echo first.
		m.until(cmd + "\n")
		out = m.until(prompt)
		if strings.Contains(out, want) {
			return out
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("waiting for %q after %q\n%s", want, cmd, out)
	return ""
}

func TestCompose(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	putFile(t, path, ".env", "REGISTRY="+hub.at+"\n")
	putFile(t, path, "client.env", "COLOR=blue\n")
	putFile(t, path, "compose.yaml", `services:
  server:
    image: "${REGISTRY}echo"
    mem_limit: 256m
    ports:
      - "8080:8888"
      - "8080:9090/udp"
    healthcheck:
      test: ["CMD-SHELL","test -s /etc/motd"]
      interval: 1s
      retries: 3
    networks:
      default:
        aliases: [echo]
  client:
    image: "${REGISTRY}box"
    mem_limit: 256m
    env_file: ./client.env
    depends_on:
      server:
        condition: service_healthy
    volumes:
      - state:/srv
      - ./shared:/out
      - ./client.env:/etc/compose-env:ro
    command: ["sh","-ec","cat note; nc echo 8888; cat /etc/compose-env > /out/result; echo $$COLOR >note; echo done"]
volumes:
  state: {}
`)
	tcp := freePort(t)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8080", tcp), 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.expect("mkdir stacks", "")
	m.expect("mkdir stacks/shared", "")
	m.expect("mv compose.yaml stacks", "")
	m.expect("mv .env stacks", "")
	m.expect("mv client.env stacks", "")
	m.send("cd stacks")
	m.until("capybara:/mnt/main/stacks> ")
	m.ask("capybara:/mnt/main/stacks> ", "timmy compose config", hub.at+"echo")
	m.ask("capybara:/mnt/main/stacks> ", "timmy compose -f ./compose.yaml config", "name: stacks")
	m.send("cd ..")
	m.until(prompt)
	const cmd = "timmy compose -f stacks/compose.yaml -p shop "
	m.ask(prompt, cmd+"config", hub.at+"echo")
	if hub.served.Load() != 0 {
		t.Fatal("config pulled an image")
	}
	m.expect(cmd+"ps", "Project is not running.\n")
	m.send(cmd + "up")
	log := m.until("client | done")
	for _, want := range []string{"server | echo service ready", "server | healthy", "client | mine", "client | tcp reply"} {
		if !strings.Contains(log, want) {
			t.Fatal(log)
		}
	}
	m.detach()
	out := waitCommand(t, m, cmd+"ps", "client  exited")
	if !strings.Contains(out, "server  healthy") || !strings.Contains(out, "8888/tcp -> 0.0.0.0:8080") {
		t.Fatal(out)
	}
	c, err := net.DialTimeout("tcp4", fmt.Sprint("127.0.0.1:", tcp), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c)
	c.Close()
	if err != nil || string(b) != "tcp reply\n" {
		t.Fatalf("%q %v", b, err)
	}
	m.expect(cmd+"down", "Stopping compose-shop.\n")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	m.expect(cmd+"ps", "Project is not running.\n")
	m.ask(prompt, cmd+"logs", "echo service stopped")
	m.ask(prompt, "timmy volume ls", "shop_state")
	m.expect("cat stacks/shared/result", "COLOR=blue\n")
	m.ask(prompt, cmd+"up -d", "Detached process")
	waitCommand(t, m, cmd+"ps", "client  exited")
	m.ask(prompt, cmd+"logs", "client | blue")
	m.expect(cmd+"down", "Stopping compose-shop.\n")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	m.expect(cmd+"ps", "Project is not running.\n")
	m.stop()
}

func TestComposeStorage(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	putFile(t, path, "compose.yaml", `services:
  app:
    image: `+hub.at+`echo
    mem_limit: 256m
    volumes:
      - new:/first
      - missing:/second
volumes:
  new:
    name: fresh
  missing:
    external: true
`)
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.ask(prompt, "timmy compose up", "file not found")
	m.expect("timmy run -v fresh:/one -v /mnt/main/.volumes/fresh:/two "+hub.at+"box", "A disk of the configuration is there twice.\n")
	m.expect("volume create small 128", "")
	m.expect("timmy run -v fresh:/one -v small:/two "+hub.at+"box", "A named volume needs a disk volume of at least 4096 MiB.\n")
	m.send("timmy volume ls")
	if got := m.until(prompt); strings.Contains(got, "fresh") || !strings.Contains(got, "small") || hub.served.Load() != 0 {
		t.Fatalf("invalid mounts created a volume or pulled an image: %s", got)
	}
	m.stop()
}

func TestComposeUnhealthy(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	putFile(t, path, "compose.yaml", `services:
  server:
    image: `+hub.at+`echo
    mem_limit: 256m
    healthcheck:
      test: ["CMD", "/bin/false"]
      interval: 100ms
      retries: 2
  client:
    image: `+hub.at+`box
    mem_limit: 256m
    depends_on:
      server:
        condition: service_healthy
`)
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.send("timmy compose up")
	got := m.until(prompt)
	for _, want := range []string{"server | unhealthy", "client: dependency server is unhealthy", "server | echo service stopped", "Roomette exited with status 1"} {
		if !strings.Contains(got, want) || strings.Contains(got, "client | Downloading") {
			t.Fatal(got)
		}
	}
	m.expect("timmy compose ps", "Project is not running.\n")
	m.stop()
}

func TestComposeExec(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	putFile(t, path, "compose.yaml", `services:
  server:
    image: `+hub.at+`echo
    mem_limit: 256m
    working_dir: /srv
    environment:
      COLOR: blue
      PS1: "box# "
`)
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	const cmd = "timmy compose -p project "
	m.expect(cmd+"exec -T server pwd", "The container or service is not running.\n")
	m.ask(prompt, cmd+"up -d", "Detached process")
	waitCommand(t, m, cmd+"ps", "server  running")
	m.expect(cmd+"exec -it missing sh", "The container or service is not running.\n")
	served := hub.served.Load()
	m.ask(prompt, cmd+`exec -T server sh -c 'echo "$COLOR in $PWD"; echo survived >flag'`, "\nblue in /srv\n")
	m.send(cmd + "exec -it server sh")
	m.until(box)
	m.ask(box, "cat flag", "\nsurvived\n")
	m.send("exit 7")
	m.until("Roomette exited with status 7\n")
	m.until(prompt)
	m.ask(prompt, cmd+"ps", "server  running")
	m.send(cmd + "logs")
	if out := m.until(prompt); strings.Contains(out, "survived") || !strings.Contains(out, "echo service ready") {
		t.Fatal(out)
	}
	if served != hub.served.Load() {
		t.Fatal("exec pulled a new image")
	}
	m.expect(cmd+"down", "Stopping compose-project.\n")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	m.ask(prompt, "timmy run -d --name plain "+hub.at+"echo", "Detached process")
	waitCommand(t, m, "log plain", "echo service ready")
	m.ask(prompt, `timmy exec plain sh -c 'cat /etc/motd'`, "\nsecond\n")
	m.expect("kill plain", "")
	m.stop()
}
