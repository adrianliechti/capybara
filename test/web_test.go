//go:build integration

package test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// browser sends what the pages of the management service send.
type browser struct {
	t       *testing.T
	url     string
	session string
	client  *http.Client
}

func (b *browser) request(method, path string, body io.Reader, headers ...string) *http.Response {
	b.t.Helper()
	req, err := http.NewRequestWithContext(b.t.Context(), method, b.url+path, body)
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Authorization", b.session)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := b.client.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp
}

func (b *browser) try(method, path, body string, headers ...string) (int, string) {
	b.t.Helper()
	resp := b.request(method, path, strings.NewReader(body), headers...)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		b.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(data)
}

func (b *browser) do(method, path, body string, headers ...string) string {
	b.t.Helper()
	code, text := b.try(method, path, body, headers...)
	if code/100 != 2 {
		b.t.Fatalf("%s %s: %d %s", method, path, code, text)
	}
	return text
}

type webGuest struct {
	Name, State string
	ID          int
	Memory      int `json:"memory_bytes"`
	Settings    *struct {
		Memory int
		Disks  []string
	}
}

func (b *browser) guest(name string) (g webGuest) {
	b.t.Helper()
	var list []webGuest
	b.get("/v1/guests", &list)
	for _, o := range list {
		if o.Name == name {
			g = o
		}
	}
	return g
}

type webVolume struct {
	Name, User         string
	Image              bool
	Size, Used, Shared uint64
	Needed             []string `json:"needed_by"`
}

func (b *browser) volumes() map[string]webVolume {
	b.t.Helper()
	var disks []struct {
		Disk        string
		Total, Free uint64
		Volumes     []webVolume
	}
	b.get("/v1/volumes", &disks)
	if len(disks) != 1 || disks[0].Disk != "" || disks[0].Free == 0 || disks[0].Free > disks[0].Total {
		b.t.Fatalf("%+v", disks)
	}
	m := map[string]webVolume{}
	for _, v := range disks[0].Volumes {
		m[v.Name] = v
	}
	return m
}

func (b *browser) get(path string, v any) {
	b.t.Helper()
	text := b.do("GET", path, "")
	if err := json.Unmarshal([]byte(text), v); err != nil {
		b.t.Fatalf("%s: %v in %s", path, err, text)
	}
}

// console types and reads until it finds something.
func (b *browser) console(name, input, want string) {
	b.t.Helper()
	path := fmt.Sprintf("/v1/guests/%s/console?id=%d", name, b.guest(name).ID)
	if input != "" {
		b.do("POST", path, input)
	}
	var seen strings.Builder
	next := "0"
	for end := time.Now().Add(2 * time.Minute); !strings.Contains(seen.String(), want); {
		if time.Now().After(end) {
			b.t.Fatalf("no %q on the console: %q", want, seen.String())
		}
		resp := b.request("GET", path+"&from="+next, nil)
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			b.t.Fatalf("console: %s %v %s", resp.Status, err, data)
		}
		seen.Write(data)
		next = resp.Header.Get("Next")
	}
}

func (b *browser) download(name string) []byte {
	b.t.Helper()
	var at struct{ Path string }
	if err := json.Unmarshal([]byte(b.do("POST", "/v1/downloads", `{"name":"`+name+`"}`)), &at); err != nil {
		b.t.Fatal(err)
	}
	resp, err := b.client.Get(b.url + at.Path) // as a link, without the session
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		b.t.Fatalf("download of %s: %s %v", name, resp.Status, err)
	}
	return data
}

// TestWeb goes the way of somebody with a browser: log in, upload an image,
// create a guest, use its console, copy volumes and reboot.
func TestWeb(t *testing.T) {
	elf := os.Getenv("TEST_IMAGE")
	if elf == "" || os.Getenv("NETWORK") != "on" {
		t.Skip("run make test-management")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	port := freePort(t)
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	free := m.free()
	m.expect("api on", "The management service starts. Type api for its address.\n")
	about := func() (token, print string) {
		t.Helper()
		for range 60 {
			m.send("api")
			out := m.until(prompt)
			match := regexp.MustCompile(`CAPYBARA=https://10\.0\.2\.15:8443#([0-9a-f]{32})\.`).FindStringSubmatch(out)
			lines := regexp.MustCompile(`(?m)^ *((?:[0-9A-F]{2}:?){16})$`).FindAllStringSubmatch(out, -1)
			if match != nil && len(lines) == 2 && strings.Contains(out, "https://10.0.2.15:8443,") {
				return match[1], lines[0][1] + lines[1][1]
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("the service did not start")
		return "", ""
	}
	token, print := about()

	var seen []byte // the certificate
	b := &browser{t: t, url: fmt.Sprintf("https://127.0.0.1:%d", port), client: &http.Client{Transport: &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: func(s tls.ConnectionState) error {
			seen = s.PeerCertificates[0].Raw
			return nil
		}},
	}}}
	for i := 0; ; i++ { // the service can still be binding its port
		if resp, err := b.client.Get(b.url); err == nil {
			resp.Body.Close()
			break
		} else if i == 50 {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	same := func(print string) {
		t.Helper()
		if got := fmt.Sprintf("%X", sha256.Sum256(seen)); got != strings.ReplaceAll(print, ":", "") {
			t.Fatalf("the certificate is %s, but api shows %s", got, print)
		}
	}
	same(print)

	// The way in
	resp := b.request("GET", "/", nil)
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Contains(page, []byte(`src="app.js"`)) || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("%s %v %s", resp.Status, resp.Header, page)
	}
	if code, _ := b.try("GET", "/v1/guests", ""); code != http.StatusUnauthorized {
		t.Fatal("guests without a session:", code)
	}
	if code, _ := b.try("POST", "/v1/session", "", "Authorization", "Bearer "+strings.Repeat("0", 32)); code != http.StatusUnauthorized {
		t.Fatal("a wrong token:", code)
	}
	logIn := func(token string) {
		t.Helper()
		var in struct{ Session string }
		if err := json.Unmarshal([]byte(b.do("POST", "/v1/session", "", "Authorization", "Bearer "+token)), &in); err != nil || in.Session == "" {
			t.Fatal("no session:", err)
		}
		b.session = "Session " + in.Session
	}
	logIn(token)
	var update struct{ Version, Problem string }
	// Only the emulated boards start from a disk with two versions here.
	b.get("/v1/update", &update)
	if none := strings.Contains(update.Problem, "nothing to update"); update.Version == "" || none != (os.Getenv("TEST_BOARD") == "") {
		t.Fatalf("%+v", update)
	}
	if code, _ := b.try("PUT", "/v1/update", "no kernel"); code != http.StatusForbidden {
		t.Fatal("a session can replace the kernel:", code)
	}
	if code, _ := b.try("POST", "/v1/command", "cat api.token"); code != http.StatusForbidden {
		t.Fatal("a session got the shell:", code)
	}

	// The machine
	var machine struct {
		Name    string
		Built   int64
		CPUs    int
		Memory  uint64 `json:"memory_bytes"`
		Free    uint64 `json:"memory_free_bytes"`
		Clock   struct{ Time int64 }
		Network struct {
			Address, Gateway string
			Bits             int
		}
		Drives []struct {
			Bytes uint64
			Main  bool
		}
	}
	b.get("/v1/machine", &machine)
	if machine.Name == "" || machine.CPUs < 1 || machine.Memory < 256<<20 || machine.Free == 0 || machine.Free > machine.Memory ||
		time.Since(time.Unix(machine.Built, 0)) > 48*time.Hour || time.Since(time.Unix(machine.Clock.Time, 0)).Abs() > time.Hour ||
		machine.Network.Address != "10.0.2.15" || machine.Network.Gateway != "10.0.2.2" || machine.Network.Bits != 24 ||
		!slices.ContainsFunc(machine.Drives, func(d struct {
			Bytes uint64
			Main  bool
		}) bool {
			return d.Main && d.Bytes >= 16<<30
		}) {
		t.Fatalf("%+v", machine)
	}

	// A new guest in one flow
	program, err := os.ReadFile(elf)
	if err != nil {
		t.Fatal(err)
	}
	b.do("PUT", "/v1/images/debian", string(program))
	settings := `{"image":"debian","guest":"","memory":300,"cpus":1,"disks":[],"ports":[{"host":8080,"guest":80}],"network":"shared","address":"","autostart":true,"restart":true}`
	create := `{"name":"shop","settings":` + settings + `,"new_disk":{"name":"shop","size_mib":6144,"from":""},"start":true}`
	if out := b.do("POST", "/v1/guests", create); strings.Contains(out, "problem") {
		t.Fatal(out)
	}
	if code, out := b.try("POST", "/v1/guests", create); code != http.StatusConflict {
		t.Fatal(code, out)
	}
	if g := b.guest("shop"); g.State != "running" || g.ID == 0 || g.Settings == nil || !slices.Equal(g.Settings.Disks, []string{"shop"}) {
		t.Fatalf("%+v", g)
	}
	b.console("shop", "", "debian# ")
	b.console("shop", "echo web-$((40+2)) >/root/note; sync; cat /root/note\r", "web-42\r\n")
	b.do("PUT", "/v1/guests/shop", strings.Replace(settings, `"disks":[],"ports":[{"host":8080,"guest":80}]`, `"disks":["shop"],"ports":[]`, 1))
	m.send("cat shop.vm")
	if text := m.until(prompt); !strings.Contains(text, "image=debian memory=300 cpus=1 disk=shop autostart=on restart=on") {
		t.Fatalf("shop.vm: %q", text)
	}

	// Volumes. A copy of one in use is a clone, which goes again.
	v := b.volumes()["shop"]
	if v.User != "shop" || v.Size != 6144<<20 || v.Used == 0 || !slices.Equal(v.Needed, []string{"shop"}) || !b.volumes()["debian"].Image {
		t.Fatalf("%+v", b.volumes())
	}
	for _, path := range []string{"/v1/volumes/shop", "/v1/guests/shop"} {
		if code, out := b.try("DELETE", path, ""); code != http.StatusConflict {
			t.Fatalf("DELETE %s: %d %s", path, code, out)
		}
	}
	b.do("POST", "/v1/volumes", `{"name":"twin","size_mib":0,"from":"shop"}`)
	if v := b.volumes()["twin"]; v.Shared == 0 || v.Shared > v.Used {
		t.Fatalf("%+v", v)
	}
	begin := time.Now()
	packed := b.download("shop")
	t.Logf("download of a volume in use, %d MiB compressed, took %v", len(packed)>>20, time.Since(begin))
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.Copy(io.Discard, z); err != nil || n != 6144<<20 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if n := len(b.volumes()); n != 3 {
		t.Fatalf("%d volumes after a download", n)
	}
	b.do("PUT", "/v1/volumes/back", string(packed), "Content-Encoding", "gzip")
	raw := bytes.Repeat([]byte("Capybara"), 300<<10)
	b.do("PUT", "/v1/volumes/raw", string(raw))
	z, err = gzip.NewReader(bytes.NewReader(b.download("raw")))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(z); err != nil || len(got) != 3<<20 || !bytes.Equal(got[:len(raw)], raw) {
		t.Fatalf("a volume comes back differently: %d bytes, %v", len(got), err)
	}

	// The volume that went through the browser has the guest's files.
	b.do("POST", "/v1/guests", `{"name":"second","settings":`+strings.Replace(settings, `"disks":[],"ports":[{"host":8080,"guest":80}]`, `"disks":["back"],"ports":[]`, 1)+`,"start":true}`)
	b.console("second", "", "debian# ")
	b.console("second", "cat /root/note\r", "web-42\r\n")

	// Many pages with a console, and clients that take nothing.
	id := b.guest("second").ID
	for range 20 {
		go func() {
			req, _ := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("%s/v1/guests/second/console?id=%d&from=999999", b.url, id), nil)
			req.Header.Set("Authorization", b.session)
			if resp, err := b.client.Do(req); err == nil {
				resp.Body.Close()
			}
		}()
	}
	for range 2 {
		c, err := tls.Dial("tcp", strings.TrimPrefix(b.url, "https://"), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "GET /v1/volumes/twin HTTP/1.1\r\nHost: 127.0.0.1\r\nAuthorization: %s\r\n\r\n", b.session)
	}
	time.Sleep(time.Second)
	var longest time.Duration
	for range 20 {
		begin := time.Now()
		b.guest("second")
		b.do("POST", fmt.Sprintf("/v1/guests/second/console?id=%d", id), "\r")
		longest = max(longest, time.Since(begin))
	}
	t.Logf("with 20 consoles and two stuck downloads, an answer took up to %v", longest)
	if longest > 3*time.Second {
		t.Error("others slow a page down")
	}

	for _, name := range []string{"second", "shop"} {
		b.do("POST", "/v1/guests/"+name+"/stop", "")
		if g := b.guest(name); g.State != "off" || g.Settings == nil {
			t.Fatalf("%+v", g)
		}
	}
	if out := b.do("GET", "/v1/guests/second/log", ""); !strings.Contains(out, "web-42") {
		t.Fatalf("the last output: %q", out)
	}
	b.do("DELETE", "/v1/guests/second", "")
	b.do("DELETE", "/v1/volumes/back", "")
	if g := b.guest("second"); g.Name != "" {
		t.Fatalf("%+v", g)
	}

	// After the reboot, the session is over and the browser finds the same
	// certificate. The guest starts by itself.
	b.do("POST", "/v1/machine/reboot", "")
	m.until("Rebooting.\n")
	m.until(prompt)
	back := func() {
		t.Helper()
		b.client.CloseIdleConnections()
		again, print := about()
		if again != token {
			t.Fatal("the token changed")
		}
		for i := 0; ; i++ {
			if resp, err := b.client.Get(b.url); err == nil {
				resp.Body.Close()
				break
			} else if i == 50 {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
		}
		same(print)
	}
	back()
	if code, _ := b.try("GET", "/v1/guests", ""); code != http.StatusUnauthorized {
		t.Fatal("the session goes on after a reboot:", code)
	}
	logIn(token)

	// The log of a crash has the console, but not the token that api printed.
	m.send("api")
	m.until(prompt)
	m.crashes = true
	m.send("crash panic")
	m.again()
	back()
	logIn(token)
	if log := b.do("GET", "/v1/machine/crash-log", ""); !strings.Contains(log, "the command crash wanted it") ||
		!strings.Contains(log, ":8443#"+strings.Repeat("*", 32)+".") || strings.Contains(log, token) {
		t.Fatal(log)
	}
	b.do("DELETE", "/v1/machine/crash-log", "")
	if g := b.guest("shop"); g.State != "running" {
		t.Fatalf("%+v", g)
	}
	b.do("POST", "/v1/guests/shop/stop", "")
	b.client.CloseIdleConnections()
	m.expect("api off", "The management service is off. Start it with api on.\n")
	if got := m.free(); got != free {
		t.Errorf("%d KiB are free, %d before", got, free)
	}
	m.stop()
}
