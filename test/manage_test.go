//go:build integration

package test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// After "api on", everything goes over the network: installing an image,
// starting a guest, its console and a web server in it.
func TestManagement(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	const debian = "debian# "
	dir := t.TempDir()
	capy := filepath.Join(dir, "capy")
	if out, err := exec.Command("go", "build", "-o", capy, "../cmd/capy").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	path := filepath.Join(dir, "disk.img")
	image(t, "create", path, "16384")
	api, web := freePort(t), freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:127.0.0.1:%d-:8080", api, web)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free := m.free()
	m.expect("api", "The management service is off. Start it with api on.\n")
	m.expect("api on", "The management service starts. Type api for its address.\n")
	address := func() string {
		t.Helper()
		for range 60 {
			m.send("api")
			if match := regexp.MustCompile(`CAPYBARA=https://10\.0\.2\.15:8443(#\S+)`).FindStringSubmatch(m.until(prompt)); match != nil {
				return fmt.Sprintf("https://127.0.0.1:%d%s", api, match[1])
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("the service did not start")
		return ""
	}
	env := address()
	try := func(env, stdin string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute) // an export on a busy computer
		defer cancel()
		cmd := exec.CommandContext(ctx, capy, args...)
		cmd.Env = append(os.Environ(), "CAPYBARA="+env)
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		return strings.ReplaceAll(string(out), "\r", ""), err
	}
	do := func(args ...string) string {
		t.Helper()
		out, err := try(env, "", args...)
		if err != nil {
			t.Fatalf("capy %v: %v, %s", args, err, out)
		}
		return out
	}
	// The service can still be binding its port.
	for i := 0; ; i++ {
		if _, err := try(env, "", "guests"); err == nil {
			break
		} else if i == 50 {
			t.Fatal("no answer from the service")
		}
		time.Sleep(100 * time.Millisecond)
	}
	hash := strings.Index(env, "#") + 1
	for _, tc := range []struct{ env, want string }{
		{env[:hash] + strings.Repeat("0", 32) + env[hash+32:], "wrong token"},
		{env[:len(env)-4] + "0000", "another key"},
	} {
		if out, err := try(tc.env, "", "guests"); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%v: %q, want %q", err, out, tc.want)
		}
	}
	if os.Getenv("TEST_BOARD") == "" { // it did not start from its disk
		const none = "there is nothing to update"
		if out := do("update"); !strings.HasPrefix(out, "version  ") || !strings.Contains(out, none) {
			t.Fatal(out)
		}
		if out, err := try(env, "", "update", elf); err == nil || !strings.Contains(out, none) {
			t.Fatalf("%v: %q", err, out)
		}
		m.send("update switch")
		if got := m.until(prompt); !strings.Contains(got, none) {
			t.Fatal(got)
		}
	}

	begin := time.Now()
	do("image", "debian", elf)
	t.Logf("image upload took %v", time.Since(begin))
	do("run", "volume create web 6144")
	do("run", "write web.vm image=debian disk=web forward=8080:80 restart=on")
	if out, err := try(env, "", "start", "nobody"); err == nil || !strings.Contains(out, "no file nobody.vm") {
		t.Fatalf("%v: %q", err, out)
	}
	if out := do("run", "temp"); !strings.Contains(out, "no sensor") && !strings.Contains(out, " C\n") {
		t.Fatal(out)
	}
	if out := do("run", "roomette"); !strings.Contains(out, "unavailable on this console") {
		t.Fatal(out)
	}
	do("start", "web")
	console := func(stdin, want string) {
		t.Helper()
		var out string
		for begin := time.Now(); time.Since(begin) < 2*time.Minute; {
			var err error
			out, err = try(env, stdin, "console", "web")
			if err != nil {
				log, _ := try(env, "", "logs", "api")
				m.send("net")
				t.Fatalf("console: %v, %s\nservice: %s\n%s", err, out, log, m.until(prompt))
			}
			if strings.Contains(out, want) {
				return
			}
			stdin = ""
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("no %q on the console: %q", want, out)
	}
	console("", debian)
	// Debian's smallest Perl has sockets, and its busybox has no httpd.
	console(`cat >/srv/www.pl <<'END'
use IO::Socket::INET;
$s = IO::Socket::INET->new(LocalPort => 80, Listen => 64, ReuseAddr => 1) or die "listen: $!";
syswrite STDOUT, "web-" . (40+2) . "\n";
while ($c = $s->accept) {
while (<$c>) { last if /^\r?$/ }
print $c "HTTP/1.0 200 OK\r\n\r\nserved by the guest\n"; close $c }
END
perl /srv/www.pl &
`, "web-42")

	// Capybara's own shell, and from there the guest's console.
	out, err := try(env, "net\nping 10.0.2.2\nnslookup 10.0.2.2\nwget http://10.0.2.2:1/\nattach 99\nps\nexit\nrm api.token\n", "console")
	if err != nil {
		t.Fatalf("shell: %v, %q", err, out)
	}
	for _, want := range []string{"gateway 10.0.2.2", "bytes from 10.0.2.2 in", "\n10.0.2.2\n", "wget: Get ", "no such process"} {
		if !strings.Contains(out, want) {
			t.Errorf("the shell did not say %q: %q", want, out)
		}
	}
	id := regexp.MustCompile(`(?m)^(\d+) +web `).FindStringSubmatch(out)
	if id == nil {
		t.Fatalf("no guest in %q", out)
	}
	for i := 0; ; i++ {
		out, err = try(env, "attach "+id[1]+"\necho shell-$((40+2))\n", "console")
		if err != nil || i == 10 {
			t.Fatalf("a guest from the shell: %v, %q", err, out)
		}
		if strings.Contains(out, "shell-42") {
			break
		}
	}

	// All connections are open at once. They are made one after another,
	// because QEMU's user network resets some of those that come together
	// before Capybara sees them.
	var conns []net.Conn
	for range 24 {
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", web), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(20 * time.Second))
		conns = append(conns, c)
		time.Sleep(20 * time.Millisecond)
	}
	var wg sync.WaitGroup
	for i, c := range conns {
		wg.Go(func() {
			if _, err := io.WriteString(c, "GET / HTTP/1.0\r\n\r\n"); err != nil {
				t.Errorf("request %d: %v", i, err)
				return
			}
			b, err := io.ReadAll(c)
			if err != nil || !strings.HasSuffix(string(b), "\r\n\r\nserved by the guest\n") {
				t.Errorf("request %d: %v, %q", i, err, b)
			}
		})
	}
	wg.Wait()
	if t.Failed() {
		t.Fatalf("guest:\n%s", do("logs", "web"))
	}
	if out := do("guests"); !strings.Contains(out, "web ") || !strings.Contains(out, "api ") {
		t.Fatal(out)
	}
	if out, err := try(env, "", "export", "web", filepath.Join(dir, "busy")); err == nil || !strings.Contains(out, "in use") {
		t.Fatalf("exported a volume in use: %v %q", err, out)
	}
	// Its Linux panics, and it stays off although it was to start again.
	try(env, "echo c >/proc/sysrq-trigger\n", "console", "web") // ends with an error too
	again := regexp.MustCompile(`web starts again in |web .* restarts 1, the last after a panic`)
	for i := 0; !again.MatchString(do("run", "ps")); i++ {
		if i == 50 {
			t.Fatal(do("run", "ps"))
		}
	}
	do("stop", "web")
	if out := do("run", "ps"); strings.Contains(out, "web") {
		t.Fatal(out)
	}
	if out := do("logs", "web"); !strings.Contains(out, "web-42") {
		t.Fatalf("log of an ended guest: %q", out)
	}
	if _, err := try(env, "", "stop", "web"); err == nil {
		t.Fatal("stopped a guest twice")
	}

	// The service stays at its address while a guest has another one.
	do("run", "write own.vm image=debian address=10.0.2.99/24,10.0.2.2")
	do("start", "own")
	for i := 0; ; i++ {
		out := do("guests")
		if regexp.MustCompile(`(?m)^own .* 10\.0\.2\.99$`).MatchString(out) {
			break
		} else if i == 100 {
			t.Fatalf("no address in %q", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	do("stop", "own")

	// A volume leaves and comes back under another name. The chunks that it
	// gets held other data before, which must not show up in its holes.
	raw, junk, back := filepath.Join(dir, "raw"), filepath.Join(dir, "junk"), filepath.Join(dir, "back")
	want := make([]byte, 40<<20)
	for i := 0; i < len(want); i += 3 << 20 {
		copy(want[i+5000:], fmt.Sprintf("block %d", i))
	}
	for name, data := range map[string][]byte{raw: want, junk: bytes.Repeat([]byte("junk"), 10<<20)} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	do("import", "junk", junk)
	do("run", "volume rm junk")
	do("import", "copy", raw)
	do("export", "copy", back)
	if got, err := os.ReadFile(back); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("the copy of a volume differs: %v, %d bytes", err, len(got))
	}
	if out, err := try(env, "", "import", "copy", raw); err == nil {
		t.Fatalf("replaced a volume: %s", out)
	}
	begin = time.Now()
	do("export", "web", filepath.Join(dir, "web"))
	t.Logf("export of Debian's volume of 6 GiB took %v", time.Since(begin))

	// The service comes back with the same identity.
	do("run", "reboot")
	m.until("Rebooting.\n")
	m.until(prompt)
	if again := address(); again != env {
		t.Fatalf("address changed from %s to %s", env, again)
	}
	m.expect("api off", "The management service is off. Start it with api on.\n")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
