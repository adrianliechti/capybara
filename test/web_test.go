//go:build integration

package test

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/status"
)

// The web console is off until somebody turns it on, and has the certificate
// whose fingerprint the machine shows.
func TestWeb(t *testing.T) {
	if os.Getenv("NETWORK") != "on" {
		t.Skip("needs a network")
	}
	path := filepath.Join(t.TempDir(), "disk.img")
	image(t, "create", path, "16384")
	port := freePort(t)
	remote := newHost(t, freePort(t))
	forward := fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443,hostfwd=tcp:%s-:22", port, remote.address)
	t.Setenv("QEMUFLAGS", strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", forward, 1))
	m := boot(t, diskArgs(path)...)
	m.until(prompt)
	const off = "The web console is off. Start it with web on.\n"
	m.expect("web", off)
	m.expect("web on", "The machine has no password yet. Choose one with the command password.\n")
	remote.login(findPrint(m.choose(secret)))
	m.expect("web", off)
	print := func() string {
		t.Helper()
		m.send("web on")
		m.until(prompt)
		text := regexp.MustCompile("([0-9A-F]{2}:){31}[0-9A-F]{2}").FindString(waitCommand(t, m, "web", "https://"))
		if text == "" {
			t.Fatal("no fingerprint")
		}
		return strings.ReplaceAll(text, ":", "")
	}
	want := print()

	client := &http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, // the fingerprint decides
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if sum := sha256.Sum256(raw[0]); !strings.EqualFold(hex.EncodeToString(sum[:]), want) {
				return errors.New("wrong certificate")
			}
			return nil
		},
	}}}
	session := ""
	do := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("https://127.0.0.1:%d/%s", port, path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Session "+session)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Body.Close() })
		return r
	}
	text := func(r *http.Response) string {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if out := text(do("GET", "", "")); !strings.Contains(out, "app.js") {
		t.Fatal(out)
	}
	if r := do("GET", "api/live", ""); r.StatusCode != 401 {
		t.Fatal(r.Status)
	}
	if r := do("POST", "api/session", `{"password":"wrong"}`); r.StatusCode != 403 {
		t.Fatal(r.Status)
	}
	signIn := func() {
		t.Helper()
		var in struct{ Session string }
		if out := text(do("POST", "api/session", `{"password":"`+secret+`"}`)); json.Unmarshal([]byte(out), &in) != nil || in.Session == "" {
			t.Fatal(out)
		}
		session = in.Session
	}
	signIn()
	// The NFS server is a host service, so it must not appear as a workload.
	m.startNFS()
	var live status.Live
	if err := json.Unmarshal([]byte(text(do("GET", "api/live", ""))), &live); err != nil {
		t.Fatal(err)
	}
	if live.Machine.Network.Address != "10.0.2.15" || live.Machine.CPUs < 1 || live.Total == 0 || live.Free == 0 || len(live.Guests) != 0 {
		t.Fatalf("%+v", live)
	}
	m.expect("nfs off", "NFS is off.\n")

	// The shell, whose answer goes on while others come and go.
	r := do("GET", "api/terminal?open=machine", "")
	id, out := r.Header.Get("Terminal"), bufio.NewReader(r.Body)
	until := func(end string) string {
		t.Helper()
		var b []byte
		for !bytes.HasSuffix(b, []byte(end)) {
			c, err := out.ReadByte()
			if err != nil {
				t.Fatalf("%q %v", b, err)
			}
			b = append(b, c)
		}
		return string(b)
	}
	until(prompt)
	for _, line := range []string{"mkdir site", "cd site"} {
		if r := do("POST", "api/terminal/"+id, line+"\r"); r.StatusCode != 200 {
			t.Fatal(r.Status)
		}
		until("> ")
	}
	do("POST", "api/terminal/"+id, "pwd\r")
	if got := until("site> "); !strings.Contains(got, "/site\r\n") {
		t.Fatalf("%q", got)
	}
	// The keys of the machine stay out of reach.
	do("POST", "api/terminal/"+id, "cat /web.key\r")
	if got := until("site> "); strings.Contains(got, "MHc") || !strings.Contains(got, "error") {
		t.Fatalf("%q", got)
	}

	// Volumes, and a backup of one with data that comes back the same.
	want200 := func(method, path, body string) string {
		t.Helper()
		r := do(method, "api/"+path, body)
		out := text(r)
		if r.StatusCode != 200 {
			t.Fatal(method, path, r.Status, out)
		}
		return out
	}
	refused := func(method, path, body, why string) {
		t.Helper()
		if r := do(method, "api/"+path, body); r.StatusCode < 400 {
			t.Fatal(method, path, r.Status)
		} else if out := text(r); !strings.Contains(out, why) {
			t.Fatal(method, path, out)
		}
	}
	download := func(what string) string {
		t.Helper()
		var v struct{ Ticket string }
		json.Unmarshal([]byte(want200("POST", "download", what)), &v)
		return want200("GET", "download/"+v.Ticket, "")
	}
	data := bytes.Repeat([]byte("Capybara"), 1<<17) // 1 MiB
	want200("POST", "volume", `{"name":"empty","mib":64}`)
	refused("POST", "volume", `{"name":"empty","mib":64}`, "")
	want200("POST", "volume/import?name=data", string(data))
	want200("POST", "volume/clone", `{"from":"data","name":"copy"}`)
	backup := download(`{"volume":"copy"}`)
	want200("POST", "volume/import?name=back", backup)
	if z, err := gzip.NewReader(strings.NewReader(download(`{"volume":"back"}`))); err != nil {
		t.Fatal(err)
	} else if b, err := io.ReadAll(z); err != nil || !bytes.Equal(b, data) {
		t.Fatal("the backup is different", len(b), err)
	}
	want200("DELETE", "volume?name=copy", "")
	var storage status.Storage
	if err := json.Unmarshal([]byte(want200("GET", "storage", "")), &storage); err != nil {
		t.Fatal(err)
	}
	names := ""
	for _, v := range storage.Disks[0].Volumes {
		names += v.Name + " "
	}
	if names != "back data empty " || len(storage.Drives) == 0 {
		t.Fatalf("%q %+v", names, storage)
	}

	// Files, also ones that are larger than one write.
	big := strings.Repeat("0123456789abcdef", 100<<10)
	want200("POST", "folder?path=/files", "")
	want200("PUT", "file?path=/files/big", big)
	refused("PUT", "file?path=/files/big", "x", "already is")
	if download(`{"path":"/files/big"}`) != big {
		t.Fatal("the file is different")
	}
	want200("PUT", "file?path=/files/big&replace=1", "small")
	if out := want200("GET", "files?path=/files", ""); strings.Count(out, `"name"`) != 1 || !strings.Contains(out, `"size":5`) {
		t.Fatal(out)
	}
	refused("DELETE", "file?path=/files", "", "not empty")
	want200("DELETE", "file?path=/files/big", "")
	want200("DELETE", "file?path=/files", "")
	refused("GET", "text?path=/web.key", "", "")
	refused("PUT", "file?path=/web.mode&replace=1", "off", "")
	refused("PUT", "file?path=/bad.vm", "what=ever", "")

	// What cannot start leaves neither settings nor volumes.
	refused("POST", "run", `{"name":"app","text":"guest=native image=none files=new","volumes":[{"name":"new","mib":64}]}`, "")
	if out := want200("GET", "storage", "") + want200("GET", "files?path=/", ""); strings.Contains(out, `"new"`) || strings.Contains(out, "app.vm") || strings.Contains(out, ".upload") {
		t.Fatal(out)
	}

	// Off means off, also for who is signed in. The certificate stays.
	m.send("web off")
	m.until(prompt)
	if b, err := io.ReadAll(out); err == nil && len(b) > 1000 {
		t.Fatalf("%q", b)
	}
	m.expect("web", off)
	client.CloseIdleConnections()
	if again := print(); again != want {
		t.Fatal("the certificate changed")
	}
	if r := do("GET", "api/live", ""); r.StatusCode != 401 {
		t.Fatal("the session goes on", r.Status)
	}
	signIn()

	// A new password from here ends the others, over SSH too, but not this one.
	refused("POST", "password", `{"old":"wrong","new":"`+another3+`"}`, "not the current password")
	remote.run("pwd")
	want200("POST", "password", `{"old":"`+secret+`","new":"`+another3+`"}`)
	want200("GET", "live", "")
	refused("POST", "session", `{"password":"`+secret+`"}`, "not the password")
	want200("POST", "session", `{"password":"`+another3+`"}`)
	if out, err := remote.command("pwd", ""); err == nil {
		t.Fatal("the SSH session goes on", out)
	}
	var system struct {
		SSH    bool
		Events []string
		Update struct{ Version string }
	}
	if out := want200("GET", "system", ""); json.Unmarshal([]byte(out), &system) != nil || !system.SSH || len(system.Events) == 0 || system.Update.Version == "" {
		t.Fatal(out)
	}
	// This machine has no slots, so it keeps no package either.
	refused("PUT", "update", strings.Repeat("x", 4096), "")
	refused("POST", "power", `{"action":"install"}`, "no update")

	// So does one from the console of the machine, for all of them.
	m.choose(another2)
	client.CloseIdleConnections()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		req, _ := http.NewRequest("GET", fmt.Sprintf("https://127.0.0.1:%d/api/live", port), nil)
		req.Header.Set("Authorization", "Session "+session)
		if r, err := client.Do(req); err == nil {
			r.Body.Close()
			if r.StatusCode == 401 {
				break
			}
			t.Fatal("the old session goes on", r.Status)
		}
		if time.Now().After(deadline) {
			t.Fatal("the console did not come back")
		}
	}
	m.send("poweroff")
}

const (
	another2 = "a different one, please"
	another3 = "one more password"
)

// A new version comes, starts and stays without anything but the web console.
func TestUpdateWeb(t *testing.T) {
	u := newUpdated(t)
	port := freePort(t)
	u.flags = strings.Replace(u.flags, "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", port), 1)
	u.start()
	u.fill()
	u.send("web on")
	u.until(prompt)
	waitCommand(t, u.machine, "web", "https://")
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // TestWeb checks it
	session := ""
	do := func(method, path string, body io.Reader, size int64) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, fmt.Sprintf("https://127.0.0.1:%d/api/%s", port, path), body)
		req.ContentLength = size
		req.Header.Set("Authorization", "Session "+session)
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode, string(out)
	}
	post := func(path, text string) (int, string) {
		return do("POST", path, strings.NewReader(text), int64(len(text)))
	}
	var in struct{ Session string }
	if _, out := post("session", `{"password":"`+secret+`"}`); json.Unmarshal([]byte(out), &in) != nil || in.Session == "" {
		t.Fatal(out)
	}
	session = in.Session
	two := u.pad("two")
	good, err := os.ReadFile(u.release("two", nil))
	if err != nil {
		t.Fatal(err)
	}
	put := func(b []byte) (int, string) {
		return do("PUT", "update", bytes.NewReader(b), int64(len(b)))
	}
	bad := bytes.Clone(good)
	bad[len(bad)/2] ^= 1
	if code, out := put(bad); code != 409 || !strings.Contains(out, "checksum is wrong") {
		t.Fatal(code, out)
	}
	if got := u.status(); strings.Contains(got, "staged") {
		t.Fatal(got)
	}
	if code, out := put(good); code != 200 {
		t.Fatal(code, out)
	}
	if code, out := post("power", `{"action":"restart"}`); code != 409 {
		t.Fatal(code, out)
	}
	if code, out := post("power", `{"action":"install"}`); code != 200 {
		t.Fatal(code, out)
	}
	client.CloseIdleConnections()
	u.confirm(two, "B")
	// The console is on in the new version too.
	waitCommand(t, u.machine, "web", "https://")
}
