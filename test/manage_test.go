//go:build integration

package test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/status"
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

// With a password, everything goes over the network: installing an image,
// starting a guest, its console and a web server in it.
func TestManagement(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "disk.img")
	image(t, "create", path, "16384")
	port, web := freePort(t), freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22,hostfwd=tcp:127.0.0.1:%d-:8080", port, web)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free := m.free()
	m.expect("ssh", "SSH and SFTP are off. Start them with ssh on.\n")
	print := findPrint(m.choose(secret))
	r := newHost(t, port)
	r.login(print)
	var host struct {
		Name       string
		CPUs       int
		Memory     uint64 `json:"memory_bytes"`
		MemoryFree uint64 `json:"memory_free_bytes"`
		Network    struct {
			Address, Gateway string
			Bits             int
		}
	}
	if err := json.Unmarshal([]byte(r.run("machine --json")), &host); err != nil {
		t.Fatal(err)
	}
	if host.Name == "" || host.CPUs < 1 || host.Memory < 256<<20 || host.MemoryFree == 0 || host.MemoryFree > host.Memory ||
		host.Network.Address != "10.0.2.15" || host.Network.Gateway != "10.0.2.2" || host.Network.Bits != 24 {
		t.Fatalf("%+v", host)
	}
	if out, err := r.command("disk label / wrong", ""); err == nil || !strings.Contains(out, "prepared secondary disk") {
		t.Fatalf("invalid label command: %v %q", err, out)
	}
	// Each connection starts in the root, even while another one uses a project.
	r.run("mkdir /project")
	const project = "services:\n  web:\n    image: nginx\n"
	r.put("/project/compose.yaml", strings.NewReader(project))
	if out, err := r.command("", "cd project\npwd\ncat compose.yaml\ncd ..\npwd\nexit\nrm project/compose.yaml\n"); err != nil || !strings.Contains(out, "/project\n"+project+"/\n") {
		t.Fatalf("console directory: %q, %v", out, err)
	}
	if got := r.run("pwd"); got != "/\n" {
		t.Fatalf("shared current directory %q", got)
	}
	m.expect("pwd", "/\n")
	m.ask(prompt, "cat /project/compose.yaml", project)
	r.run("rm project/compose.yaml")
	r.run("rm project")
	if os.Getenv("TEST_BOARD") == "" { // it did not start from its disk
		const none = "there is nothing to update"
		if out := r.run("update"); !strings.Contains(out, none) {
			t.Fatal(out)
		}
		if out, err := r.command("update check", ""); err == nil || !strings.Contains(out, none) {
			t.Fatalf("%v: %q", err, out)
		}
		m.send("update switch")
		if got := m.until(prompt); !strings.Contains(got, none) {
			t.Fatal(got)
		}
	}

	begin := time.Now()
	f, err := os.Open(elf)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err = r.exec(fmt.Sprintf("image import mola %d", info.Size()), f, io.Discard); err != nil {
		t.Fatal(err)
	}
	f.Close()
	t.Logf("image upload took %v", time.Since(begin))
	r.run("volume create web 6144")
	if got := r.run("ls .volumes"); !strings.Contains(got, "image") || !strings.Contains(got, "mola") ||
		!strings.Contains(got, "disk") || !strings.Contains(got, "6442450944  web") || strings.Contains(got, ".files") {
		t.Fatal(got)
	}
	r.put("/web.vm", strings.NewReader("image=mola disk=web forward=8080:80 restart=on"))
	if out, err := r.command("start nobody", ""); err == nil || !strings.Contains(out, "no file nobody.vm") {
		t.Fatalf("%v: %q", err, out)
	}
	if out := r.run("temp"); !strings.Contains(out, "no sensor") && !strings.Contains(out, " C\n") {
		t.Fatal(out)
	}
	r.run("start web")
	if out, err := r.command("rm web.vm", ""); err == nil {
		t.Fatalf("deleted a running guest's settings: %q", out)
	}
	c := r.transfer()
	if c.Remove("/web.vm") == nil || c.Rename("/web.vm", "/moved.vm") == nil {
		t.Fatal("SFTP removed a running guest's settings")
	}
	c.Close()
	if out, err := r.command("volume rm web", ""); err == nil {
		t.Fatalf("deleted a running guest's disk: %q", out)
	}
	if out := r.run("guests --json"); !strings.Contains(out, "\"state\":\"running\"") || !strings.Contains(out, "\"disks\":[\"web\"]") {
		t.Fatal(out)
	}
	console := func(stdin, want string) {
		t.Helper()
		var out string
		for begin := time.Now(); time.Since(begin) < 2*time.Minute; {
			var err error
			out, err = r.command("attach web", stdin)
			if err != nil {
				log, _ := r.command("log sshd", "")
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
	console("", linux)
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
	out, err := r.command("", "net\nping 10.0.2.2\nnslookup 10.0.2.2\nwget http://10.0.2.2:1/\nattach 99\nps\nexit\nrm web.vm\n")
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
		out, err = r.command("", "attach "+id[1]+"\necho shell-$((40+2))\n")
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
		t.Fatalf("guest:\n%s", r.run("log web"))
	}
	if out := r.run("guests"); !strings.Contains(out, "web ") || strings.Contains(out, "sshd ") {
		t.Fatal(out)
	}
	if err := r.exec("volume export web", nil, io.Discard); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("exported a volume in use: %v", err)
	}
	// A live backup takes a private clone. Check the complete stream and
	// verify the clone is gone before restarting the guest.
	var packed bytes.Buffer
	begin = time.Now()
	if err := r.exec("volume export web --clone --gzip", nil, &packed); err != nil {
		t.Fatal(err)
	}
	t.Logf("live backup of Debian's volume of 6 GiB took %v", time.Since(begin))
	z, err := gzip.NewReader(&packed)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, z); err != nil || n != 6144<<20 {
		t.Fatalf("backup: %d bytes, %v", n, err)
	}
	z.Close()
	var disks []status.DiskVolumes
	data := r.run("volume --json")
	if err := json.Unmarshal([]byte(data), &disks); err != nil {
		t.Fatal(err, data)
	}
	var found bool
	for _, d := range disks {
		for _, v := range d.Volumes {
			if d.Disk == "" && v.Name == "web" {
				found = v.User == "web" && v.Shared == 0 && v.Used != 0 && slices.Equal(v.Needed, []string{"web"})
			}
		}
	}
	if !found {
		t.Fatalf("the backup left an unexpected volume state: %s", data)
	}
	// A panic schedules a restart. A manual stop cancels it.
	r.command("attach web", "echo c >/proc/sysrq-trigger\n")
	again := regexp.MustCompile(`web starts again in |web .* restarts 1, the last after a panic`)
	for i := 0; !again.MatchString(r.run("ps")); i++ {
		if i == 50 {
			t.Fatal(r.run("ps"))
		}
	}
	r.run("kill web")
	if out := r.run("ps"); strings.Contains(out, "web") {
		t.Fatal(out)
	}
	if out := r.run("log web"); !strings.Contains(out, "web-42") {
		t.Fatalf("log of an ended guest: %q", out)
	}
	if _, err := r.command("kill web", ""); err == nil {
		t.Fatal("stopped a guest twice")
	}

	// The service stays at its address while a guest has another one.
	r.run("write own.vm image=mola address=10.0.2.99/24,10.0.2.2")
	r.run("start own")
	for i := 0; ; i++ {
		out := r.run("guests")
		if regexp.MustCompile(`(?m)^own .* 10\.0\.2\.99$`).MatchString(out) {
			break
		} else if i == 100 {
			t.Fatalf("no address in %q", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	r.run("kill own")

	// The service comes back with the same identity.
	r.run("reboot")
	m.until("Rebooting.\n")
	m.until(prompt)
	if again := m.print(); again != print {
		t.Fatalf("the host key changed from %s to %s", print, again)
	}
	r.login(print)
	if out := r.run("guests"); !strings.Contains(out, "web ") || !strings.Contains(out, "off") {
		t.Fatal(out)
	}
	// Enable autostart explicitly. After a crash we can still reach the
	// machine, inspect the redacted crash log and stop the restarted guest.
	r.put("/web.vm", strings.NewReader("image=mola disk=web autostart=on"))
	m.choose(secret)
	m.crashes = true
	m.send("crash panic")
	m.again()
	r.login(m.print())
	log := r.run("cat /crash.log")
	if !strings.Contains(log, "the command crash wanted it") ||
		!strings.Contains(log, another+strings.Repeat("*", len(secret))) || strings.Contains(log, secret) {
		t.Fatal("crash log missing, incomplete or contains a plaintext password")
	}
	r.run("rm /crash.log")
	if _, err := r.command("cat /crash.log", ""); err == nil {
		t.Fatal("deleted crash log is still readable")
	}
	var guests []status.Guest
	data = r.run("guests --json")
	if err := json.Unmarshal([]byte(data), &guests); err != nil || !slices.ContainsFunc(guests, func(g status.Guest) bool {
		return g.Name == "web" && g.State == "running" && g.Settings != nil && g.Settings.Autostart
	}) {
		t.Fatalf("autostart after crash: %v %s", err, data)
	}
	r.run("kill web")
	m.expect("ssh off", "SSH and SFTP are off. Start them with ssh on.\n")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
