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
	alias := m.rootAlias()
	m.ask(prompt, "timmy compose config", "name: default")
	m.ask(prompt, "timmy compose -f "+alias+"/compose.yaml --env-file /.env config", "name: default")
	m.ask(prompt, "timmy compose -f /compose.yaml --env-file "+alias+"/.env config", hub.at+"echo")
	m.expect("timmy compose --env-file /mnt/missing/.env config", "Compose input files must be inside the project directory.\n")
	m.expect("mkdir stacks", "")
	m.expect("mkdir stacks/shared", "")
	m.expect("mv compose.yaml stacks", "")
	m.expect("mv .env stacks", "")
	m.expect("mv client.env stacks", "")
	m.send("cd stacks")
	m.until("capybara:/stacks> ")
	m.ask("capybara:/stacks> ", "timmy compose config", hub.at+"echo")
	m.ask("capybara:/stacks> ", "timmy compose -f ./compose.yaml config", "name: stacks")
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
	m.expect("timmy run -v fresh:/one -v /.volumes/fresh:/two "+hub.at+"box", "A disk of the configuration is there twice.\n")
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

func TestComposeRemote(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	defaultDisk(t, path)
	port := freePort(t)
	flags := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", flags, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	r := newRemote(t, port)
	r.login(findPrint(m.choose(secret)))
	capy := func(args ...string) string {
		t.Helper()
		out, err := r.try("", "", args...)
		if err != nil {
			t.Fatalf("capy %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return out
	}
	capy("run", "mkdir", "shop")
	upload := func(name, text string) {
		t.Helper()
		file := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		capy("put", file, "shop/"+name)
	}
	upload(".env", "REGISTRY="+hub.at+"\nLABEL=ready\n")
	upload("compose.yaml", `services:
  a:
    image: "${REGISTRY}echo"
    mem_limit: 256m
    ports: ["127.0.0.1:8811:8888", "127.0.0.1:9911:9090/udp"]
  b:
    image: "${REGISTRY}echo"
    mem_limit: 256m
    ports: ["8822:8888"]
`)
	project := []string{"timmy", "compose", "-f", "shop/compose.yaml"}
	compose := func(args ...string) string {
		t.Helper()
		return capy(append(project, args...)...)
	}
	compose("config", "-q")
	upload("test.env", "MODE=ci-${LABEL}\n")
	upload("compose.override.yaml", `services:
  a:
    profiles: [web]
  b:
    profiles: [manual]
  check:
    profiles: [test]
    image: "${REGISTRY}box"
    mem_limit: 256m
    command: ["sh", "-ec", "echo ${MODE:-local}"]
`)
	for _, opt := range []string{"-f", "--env-file"} {
		out, err := r.try("", "", "timmy", "compose", "-f", "shop/compose.yaml", opt, ".env", "config", "-q")
		if err == nil || !strings.Contains(out, "inside the project directory") {
			t.Fatalf("outside file accepted: %s, %v %q", opt, err, out)
		}
	}
	out := compose("-f", "shop/compose.override.yaml", "--env-file", "shop/.env", "--env-file", "shop/test.env", "--profile", "test", "run", "--exit-code-from", "check")
	if !strings.Contains(out, "check | ci-ready") || strings.Contains(out, "a | ") || strings.Contains(out, "b | ") {
		t.Fatal(out)
	}
	// Automatic discovery uses the override. An explicit -f below uses
	// just the original file and the two services without profiles.
	m.send("cd shop")
	m.until("capybara:/shop> ")
	m.ask("capybara:/shop> ", "timmy compose config --profiles", "\nmanual\ntest\nweb\n")
	m.ask("capybara:/shop> ", "timmy compose --profile test config --services", "\ncheck\n")
	m.send("cd")
	m.until(prompt)
	if out := compose("up", "-d"); !strings.Contains(out, "Detached process") {
		t.Fatal(out)
	}
	until := time.Now().Add(2 * time.Minute)
	for {
		out := capy("guests")
		if strings.Count(out, "running") == 2 && strings.Contains(out, "compose-shop") {
			break
		}
		if !strings.Contains(out, "compose-shop") || time.Now().After(until) {
			t.Fatalf("guests: %s\nlog: %s", out, compose("logs"))
		}
		time.Sleep(350 * time.Millisecond)
	}
	if out := compose("ps", "b"); !strings.Contains(out, "b  running") || !strings.Contains(out, "0.0.0.0:8822") || strings.Contains(out, "a  running") || strings.Contains(out, ":8811") {
		t.Fatal(out)
	}
	if out := compose("port", "a", "8888"); strings.TrimSpace(out) != "127.0.0.1:8811" {
		t.Fatal(out)
	}
	if out := compose("port", "--protocol", "udp", "a", "9090"); strings.TrimSpace(out) != "127.0.0.1:9911" {
		t.Fatal(out)
	}
	if out, err := r.try("", "", append(project, "port", "b", "9090")...); err == nil || !strings.Contains(out, "does not publish") {
		t.Fatalf("missing port: %v: %s", err, out)
	}
	if out := compose("exec", "-T", "b", "sh", "-c", "echo 'through capy'"); !strings.Contains(out, "through capy") {
		t.Fatal(out)
	}
	checkLog := func() {
		t.Helper()
		if out := compose("logs", "a"); !strings.Contains(out, "a | echo service ready") || strings.Contains(out, "b |") {
			t.Fatal(out)
		}
	}
	checkLog()
	compose("down")
	m.until("Roomette exited with status 0")
	m.until(prompt)
	checkLog()
	m.stop()
}

func TestComposeExitCode(t *testing.T) {
	hub := newRegistry(t, "echo")
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "1024")
	for _, code := range []int{0, 7} {
		putFile(t, path, fmt.Sprintf("ci%d.yaml", code), fmt.Sprintf(`services:
  server:
    image: %secho
    mem_limit: 256m
  tests:
    image: %sbox
    mem_limit: 256m
    depends_on: [server]
    command: ["sh", "-c", "echo checked; exit %d"]
`, hub.at, hub.at, code))
	}
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	m.ask(prompt, "timmy compose -f ci0.yaml config --services", "\nserver\ntests\n")
	m.ask(prompt, "timmy compose -f ci0.yaml config --images", hub.at+"echo")
	m.ask(prompt, "timmy compose -f ci0.yaml run --exit-code-from missing", "no active service missing")
	if hub.served.Load() != 0 {
		t.Fatal("configuration queries started a pull")
	}
	for _, code := range []int{0, 7} {
		m.send(fmt.Sprintf("timmy compose -f ci%d.yaml run --exit-code-from tests", code))
		out := m.until(prompt)
		for _, want := range []string{"tests | checked", "server | echo service stopped", fmt.Sprintf("Roomette exited with status %d", code)} {
			if !strings.Contains(out, want) {
				t.Fatal(out)
			}
		}
		m.expect("timmy compose ps", "Project is not running.\n")
	}
	m.stop()
}
