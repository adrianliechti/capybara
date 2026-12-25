package web

import (
	"bytes"
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAccess(t *testing.T) {
	s := start(t, newFake())
	program := s.logIn(true)
	for _, c := range []struct {
		authorization, method, path string
		code                        int
	}{
		{"", "GET", "/", 200},
		{"", "GET", "/icon.svg", 200},
		{"", "GET", "/index.html", 404},
		{"", "GET", "/../web.go", 404},
		{"", "POST", "/", 405},
		{"", "GET", "/v1/guests", 401},
		{"", "OPTIONS", "/v1/guests", 401},
		{"", "GET", "/v1/nothing", 401},
		{"Session", "GET", "/v1/guests", 401},
		{"Basic " + secret, "GET", "/v1/guests", 401},
		{"Session " + secret, "GET", "/v1/guests", 401},
		{"Bearer " + strings.TrimPrefix(s.session, "Session "), "GET", "/v1/guests", 401},
		{program, "GET", "/v1/guests", 200},
		{program, "POST", "/v1/command", 200},
		{s.session, "GET", "/v1/guests", 200},
		{s.session, "GET", "/v1/nothing", 404},
		{s.session, "POST", "/v1/session", 415}, // a session cannot make itself longer
		{s.session, "POST", "/v1/command", 403},
		{s.session, "PUT", "/v1/update", 403},
	} {
		if code, body := s.as(c.authorization, c.method, c.path, ""); code != c.code {
			t.Errorf("%s %s as %.12q: %d %q instead of %d", c.method, c.path, c.authorization, code, body, c.code)
		} else if strings.Contains(body, secret) {
			t.Errorf("%s %s shows the password", c.method, c.path)
		}
	}
	const json = "application/json"
	for _, c := range []struct {
		kind, body string
		code       int
	}{
		{json, `{"password":"correct horse"}`, 401},
		{json, `{"password":""}`, 401},
		{json, `{}`, 401},
		{json, `{"password":`, 400},
		{"text/plain", `{"password":"` + secret + `"}`, 415}, // any site can have a browser send this
	} {
		if code, body := s.as("", "POST", "/v1/session", c.body, "Content-Type", c.kind); code != c.code || strings.Contains(body, "session\"") {
			t.Errorf("a login with %s %s: %d %q", c.kind, c.body, code, body)
		}
	}
	if code, _ := s.do("DELETE", "/v1/session", ""); code != 200 {
		t.Fatal("cannot log out")
	}
	if code, _ := s.do("GET", "/v1/guests", ""); code != 401 {
		t.Fatal("the session goes on after the end", code)
	}
}

func TestSessions(t *testing.T) {
	var s sessions
	valid := func(id string, at time.Time) bool {
		ok, _ := s.valid(id, at)
		return ok
	}
	now := time.Now()
	a, program := s.start(now, false), s.start(now, true)
	if !valid(a, now) || valid(a+"x", now) || valid("", now) {
		t.Fatal("valid is wrong")
	}
	if valid(a, now.Add(idleSession+time.Second)) {
		t.Fatal("a session without requests goes on")
	}
	for at := now; at.Before(now.Add(longSession)); at = at.Add(idleSession / 2) {
		if !valid(a, at) {
			t.Fatal("a session in use ended after", at.Sub(now))
		}
	}
	if _, ok := s.valid(program, now.Add(longSession-time.Second)); !ok {
		t.Fatal("a program has to log in again after a pause")
	}
	if valid(program, now.Add(longSession+time.Second)) || valid(a, now.Add(longSession+time.Second)) {
		t.Fatal("a session never ends")
	}
	later := now.Add(longSession + time.Minute)
	var ids []string
	for i := range maxSessions {
		ids = append(ids, s.start(later.Add(time.Duration(i)*time.Second), false))
	}
	later = later.Add(time.Minute)
	valid(ids[0], later) // so the second one is the oldest
	ids = append(ids, s.start(later, false))
	for i, id := range ids {
		if valid(id, later) != (i != 1) {
			t.Error("session", i, "is not as expected")
		}
	}
	if len(s.open) != maxSessions {
		t.Error(len(s.open), "sessions")
	}
}

func TestGuesses(t *testing.T) {
	var g guesses
	now := time.Now()
	a, b := netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("10.0.0.2")
	guess := func(from netip.Addr, right bool) (bool, time.Duration) {
		return g.try(from, now, func() bool { return right })
	}
	for i := range freeGuesses {
		if ok, wait := guess(a, false); ok || wait > 0 {
			t.Fatal("guess", i, "had to wait", wait)
		}
	}
	if ok, wait := guess(a, true); ok || wait <= 0 {
		t.Fatal("the right password worked during the pause")
	}
	if ok, _ := guess(b, true); !ok {
		t.Fatal("another address has to wait too")
	}
	now = now.Add(guessPause)
	if ok, wait := guess(a, false); ok || wait > 0 {
		t.Fatal("no guess after the pause")
	}
	if _, wait := guess(a, false); wait <= 0 {
		t.Fatal("two guesses after one pause")
	}
	now = now.Add(guessPause)
	if ok, _ := guess(a, true); !ok {
		t.Fatal("the right password does not work after the pause")
	}
	for i := range 3 * maxAddresses {
		guess(netip.AddrFrom4([4]byte{10, 1, byte(i >> 8), byte(i)}), false)
	}
	if len(g.wrong) > maxAddresses {
		t.Fatal(len(g.wrong), "addresses")
	}

	s := start(t, newFake())
	for range freeGuesses {
		if code, _ := s.as("", "POST", "/v1/session", `{"password":"wrong"}`, "Content-Type", "application/json"); code != 401 {
			t.Fatal(code)
		}
	}
	resp := s.request("", "POST", "/v1/session", `{"password":"`+secret+`"}`, "Content-Type", "application/json")
	resp.Body.Close()
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Fatal(resp.Status, resp.Header)
	}
	if code, _ := s.do("GET", "/v1/guests", ""); code != 200 {
		t.Fatal("guesses of others end a session", code)
	}
}

func TestLocalName(t *testing.T) {
	for host, want := range map[string]bool{
		"192.168.1.5:8443": true, "192.168.1.5": true, "[fe80::1]:8443": true, "localhost:8443": true, "capybara": true,
		"capybara.local:8443": true, "Box.LAN": true, "box.home.arpa.": true, "vm.fritz.internal": true,
		"evil.example:8443": false, "192.168.1.5.nip.io:8443": false, "local.evil.com": false, "evillocal.com": false, "": false, "1.2.3.4.": false,
	} {
		if localName(host) != want {
			t.Errorf("%q: %v", host, !want)
		}
	}
	// A page under somebody else's name gets nothing. A program knows the
	// machine by its certificate and can use any name.
	s := start(t, newFake())
	for _, c := range []struct {
		authorization, path string
		code                int
	}{{"", "/", 421}, {"", "/download/x", 421}, {s.session, "/v1/guests", 401}, {s.logIn(true), "/v1/guests", 200}} {
		if code, _ := s.as(c.authorization, "GET", c.path, "", "Host", "evil.example:8443"); code != c.code {
			t.Errorf("%s: %d instead of %d", c.path, code, c.code)
		}
	}
}

func TestPages(t *testing.T) {
	s := start(t, newFake())
	if _, ok := pages()["/"]; !ok {
		t.Fatal(`there are no pages, type "make web" first`)
	}
	for path, p := range pages() {
		want := p.data
		if p.packed {
			z, err := gzip.NewReader(bytes.NewReader(p.data))
			if err != nil {
				t.Fatal(path, err)
			}
			want, _ = io.ReadAll(z)
		}
		// The first client unpacks by itself, the second one cannot.
		for _, header := range [][]string{nil, {"Accept-Encoding", "identity"}} {
			resp := s.request("", "GET", path, "", header...)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 || p.kind == "" || resp.Header.Get("Content-Type") != p.kind || !bytes.Equal(body, want) {
				t.Error(path, header, resp.Status, resp.Header)
			}
		}
		resp := s.request("", "GET", path, "", "Accept-Encoding", "gzip")
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		h := resp.Header
		if !bytes.Equal(body, p.data) || (h.Get("Content-Encoding") == "gzip") != p.packed {
			t.Error(path, "comes unpacked", h)
		}
		policy := h.Get("Content-Security-Policy")
		if !strings.HasPrefix(policy, "default-src 'none'; script-src 'self'; ") || !strings.Contains(policy, "frame-ancestors 'none'") ||
			strings.Contains(policy, "unsafe") || h.Get("X-Frame-Options") != "DENY" || h.Get("X-Content-Type-Options") != "nosniff" ||
			h.Get("Access-Control-Allow-Origin") != "" {
			t.Error(path, "is not protected:", h)
		}
		if code, body := s.as("", "GET", path, "", "If-None-Match", h.Get("ETag")); code != 304 || body != "" {
			t.Error(path, "comes twice", code)
		}
		// Nothing from elsewhere, and nothing that the policy would stop.
		text := string(want)
		if strings.HasSuffix(path, ".js") {
			continue
		}
		if regexp.MustCompile(`(src|href)="?(https?:|data:)|@import|<script>|<style`).MatchString(text) || strings.HasSuffix(path, ".css") && strings.Contains(text, "url(") {
			t.Error(path, "loads something")
		}
	}
	resp := s.request(s.session, "GET", "/v1/guests", "")
	resp.Body.Close()
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("answers stay in the browser:", resp.Header)
	}
}

// TestSources looks for ways in which a text from a guest could become HTML, and
// for places that outlive the session. The libraries have some of these words
// too, so this is about the pages alone, and the policy is about all of it.
func TestSources(t *testing.T) {
	files, _ := filepath.Glob("../../web/src/*.ts*")
	if len(files) < 10 {
		t.Fatal(files)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"http://", "https://", "innerHTML", "InnerHTML", "outerHTML", "insertAdjacentHTML", "document.write", "eval(", "javascript:", "document.cookie", "localStorage"} {
			if strings.Contains(string(b), bad) && !(bad == "localStorage" && filepath.Base(name) == "prefs.ts") {
				t.Errorf("%s has %q", name, bad)
			}
		}
	}
}

func TestSettings(t *testing.T) {
	for _, text := range []string{
		"memory=256 cpus=1",
		"image=mola memory=1024 cpus=4 disk=web disk=usb:data disk=usb2 forward=8080:80 forward=2222:22 autostart=on restart=on",
		"guest=mola memory=512 cpus=1 network=own",
		"run=postgres:19 memory=1024 cpus=1 mount=usb:pgdata:/var/lib/postgresql mount=assets:/srv:ro forward=5432:5432",
		"guest=timmy run=nginx:1.29 arg=nginx-debug env=A=1 memory=512 cpus=1 disk=web forward=8080:80",
		"image=tool guest=native files=home arg=-p arg=foo=bar env=FLAG=1 env=HOME=/tmp memory=256 cpus=1",
		"memory=512 cpus=1 address=192.168.1.50/24,192.168.1.1",
	} {
		s := readSettings(text)
		if got, err := s.text(); err != nil || got != text {
			t.Errorf("%q became %q, %v", text, got, err)
		}
	}
	if s := readSettings("disk=web new=thing"); !slices.Equal(s.Other, []string{"new=thing"}) || s.Memory != 256 || s.CPUs != 1 {
		t.Errorf("%+v", s)
	}
	for want, change := range map[string]func(s *Settings){
		"is not valid":     func(s *Settings) { s.Memory = 1 },
		"has a space":      func(s *Settings) { s.Disks = []string{"web autostart=on"} },
		"one of this page": func(s *Settings) { s.Ports = []Port{{8443, 80}} },
		"is there twice":   func(s *Settings) { s.Ports = []Port{{80, 80}, {80, 81}} },
		"are not valid":    func(s *Settings) { s.Network = "none" },
		"a character":      func(s *Settings) { s.Image = "\u00fc" },
	} {
		s := readSettings("")
		change(&s)
		if text, err := s.text(); err == nil || !strings.Contains(err.Error(), want) && want != "is not valid" {
			t.Errorf("%s: %q, %v", want, text, err)
		}
	}
}

func TestGuests(t *testing.T) {
	f := newFake()
	f.files["web.vm"] = "image=mola disk=web forward=8080:80 autostart=on"
	f.files["broken.vm"] = "memory=much"
	f.running["web"], f.running["loose"] = 7, 8
	f.logs["web"], f.logs["gone"] = "hello", "last words"
	f.volumes = []*fakeVolume{{"mola", true, make([]byte, 1<<20), ""}, {"web", false, make([]byte, 4<<20), "web"}}
	s := start(t, f)
	list := func() map[string]*Guest {
		var l []*Guest
		s.get("/v1/guests", &l)
		m := map[string]*Guest{}
		for _, g := range l {
			m[g.Name] = g
		}
		return m
	}
	l := list()
	if g := l["web"]; g.State != "running" || g.ID != 7 || g.Memory != 300<<20 || !g.Log || g.Settings == nil || g.Settings.Ports[0] != (Port{8080, 80}) || g.Problem != "" {
		t.Errorf("%+v", g)
	}
	if g := l["broken"]; g.State != "off" || g.Problem == "" || g.Settings == nil {
		t.Errorf("%+v", g)
	}
	if g := l["loose"]; g.State != "running" || g.Settings != nil {
		t.Errorf("%+v", g)
	}
	if !l["api"].Service || l["mola"] != nil || l["timmy"] != nil {
		t.Errorf("unexpected guest inventory: %+v", l)
	}
	var machine struct {
		Bundled []string `json:"bundled_guests"`
	}
	s.get("/v1/machine", &machine)
	if !slices.Equal(machine.Bundled, []string{"mola", "timmy"}) {
		t.Errorf("missing launchers: %+v", machine)
	}

	settings := `"settings":{"image":"mola","guest":"","memory":512,"cpus":2,"disks":[],"ports":[],"network":"shared","address":"","autostart":true,"restart":false}`
	create := func(name, more string) (int, string) {
		return s.do("POST", "/v1/guests", `{"name":"`+name+`",`+settings+more+`}`)
	}
	if code, body := create("shop", `,"new_disk":{"name":"shop","size_mib":8,"from":""},"start":true`); code != 200 || strings.Contains(body, "problem") {
		t.Fatal(code, body)
	}
	if got := f.files["shop.vm"]; got != "image=mola memory=512 cpus=2 disk=shop autostart=on" {
		t.Errorf("shop.vm has %q", got)
	}
	if g := list()["shop"]; g.State != "running" || f.volume("shop") == nil {
		t.Errorf("%+v", g)
	}
	if code, body := create("copy", `,"new_disk":{"name":"copy","size_mib":0,"from":"web"}`); code != 200 || f.said() != "write copy.vm image=mola memory=512 cpus=2 disk=copy autostart=on" {
		t.Fatal(code, body, f.said())
	}
	for _, c := range []struct {
		name, more, want string
		code             int
	}{
		{"shop", "", "already is a guest shop", 409},
		{"loose", "", "already is a guest loose", 409},
		{"a b", "", "no spaces", 400},
		{"x;rm", "", "no spaces", 400},
		{"12", "", "cannot be a number", 400},
		{"api", "", "management service", 400},
		{strings.Repeat("a", 60), "", "1 to", 400},
		{"new", `,"new_disk":{"name":"web","size_mib":8,"from":""}`, "already is something", 409},
		{"new", `,"new_disk":{"name":"new","size_mib":0,"from":""}`, "1 MiB to 512 GiB", 409},
		{"new", `,"new_disk":{"name":"usb:new","size_mib":0,"from":"web"}`, "same disk", 409},
		{"new", `,"new_disk":{"name":"new","size_mib":0,"from":"nothing"}`, "does not exist", 409},
		{"new", `,"surprise":1`, "not valid", 400},
	} {
		if code, body := create(c.name, c.more); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s%s: %d %s", c.name, c.more, code, body)
		}
	}
	// The file could not be written, so the volume goes again.
	f.mu.Lock()
	volumes := len(f.volumes)
	f.mu.Unlock()
	s.service.sys.Run = func(line string) (string, error) {
		if strings.HasPrefix(line, "write ") {
			return "error: disk full\n", nil
		}
		return f.run(line)
	}
	if code, body := create("new", `,"new_disk":{"name":"new","size_mib":8,"from":""}`); code != 409 || body != "There is not enough free space on the disk." || len(f.volumes) != volumes {
		t.Error(code, body, len(f.volumes), "volumes")
	}
	s.service.sys.Run = f.run

	if code, body := s.do("PUT", "/v1/guests/web", `{"memory":300,"cpus":1,"disks":["web"],"network":"own"}`); code != 200 || f.files["web.vm"] != "memory=300 cpus=1 disk=web network=own" {
		t.Error(code, body, f.files["web.vm"])
	}
	if g := list()["web"]; g.Settings.Memory != 300 {
		t.Error("the old settings are still there")
	}
	if code, _ := s.do("PUT", "/v1/guests/nobody", `{}`); code != 404 {
		t.Error("change of nobody:", code)
	}
	if code, body := s.do("DELETE", "/v1/guests/web", ""); code != 409 || !strings.Contains(body, "still runs") {
		t.Error(code, body)
	}
	if code, body := s.do("DELETE", "/v1/guests/mola", ""); code != 404 {
		t.Error(code, body)
	}
	if code, body := s.do("DELETE", "/v1/guests/copy", ""); code != 200 || f.files["copy.vm"] != "" {
		t.Error(code, body)
	}
	if code, body := s.do("GET", "/v1/guests/gone/log", ""); code != 404 { // it is no guest any more
		t.Error(code, body)
	}
	if code, body := s.do("GET", "/v1/guests/web/log", ""); code != 200 || body != "hello" {
		t.Error(code, body)
	}
}

func squeeze(data []byte, comment string) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Comment = comment
	z.Write(data)
	z.Close()
	return b.String()
}

func TestVolumes(t *testing.T) {
	f := newFake()
	f.files["web.vm"] = "disk=web"
	f.files["db.vm"] = "run=postgres:19 mount=old:/var/lib/postgresql"
	data := make([]byte, 3<<20)
	rand.Read(data[1<<20 : 1<<20+5000])
	f.volumes = []*fakeVolume{{"web", false, data, "web"}, {"old", false, slices.Clone(data), ""}}
	s := start(t, f)
	var disks []DiskVolumes
	s.get("/v1/volumes", &disks)
	if needed := disks[0].Volumes[0].Needed; !slices.Equal(needed, []string{"db"}) {
		t.Fatalf("mount used by %v", needed)
	}
	if v := disks[0].Volumes[1]; len(disks) != 1 || v.Name != "web" || v.User != "web" || v.Size != 3<<20 || !slices.Equal(v.Needed, []string{"web"}) {
		t.Fatalf("%+v", disks)
	}
	for _, c := range []struct {
		method, path, body, want string
		code                     int
	}{
		{"POST", "/v1/volumes", `{"name":"new","size_mib":2,"from":""}`, "", 200},
		{"POST", "/v1/volumes", `{"name":"new","size_mib":2,"from":""}`, "already", 409},
		{"POST", "/v1/volumes", `{"name":"copy","size_mib":0,"from":"web"}`, "", 200},
		{"POST", "/v1/volumes", `{"name":"usb","size_mib":2,"from":""}`, "whole disk", 400},
		{"POST", "/v1/volumes", `{"name":"sata2","size_mib":2,"from":""}`, "whole disk", 400},
		{"POST", "/v1/volumes", `{"name":"satan:x","size_mib":2,"from":""}`, "no disk", 400},
		{"POST", "/v1/volumes", `{"name":"disk:x","size_mib":2,"from":""}`, "no disk", 400},
		{"POST", "/v1/volumes", `{"name":"../x","size_mib":2,"from":""}`, "no spaces", 400},
		{"DELETE", "/v1/volumes/web", "", "Stop it first", 409},
		{"DELETE", "/v1/volumes/nothing", "", "no volume", 404},
		{"DELETE", "/v1/volumes/copy", "", "", 200},
	} {
		if code, body := s.do(c.method, c.path, c.body); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s %s %s: %d %q", c.method, c.path, c.body, code, body)
		}
	}

	if code, body := s.do("PUT", "/v1/volumes/raw", string(data[:2<<20-100])); code != 200 || !bytes.Equal(f.volume("raw").data[:2<<20-100], data[:2<<20-100]) {
		t.Error(code, body)
	}
	packed := squeeze(data, fmt.Sprintf(sizeComment, len(data)))
	if code, body := s.as(s.session, "PUT", "/v1/volumes/packed", packed, "Content-Encoding", "gzip"); code != 200 || !bytes.Equal(f.volume("packed").data, data) {
		t.Error(code, body)
	}
	for name, c := range map[string]struct {
		body    string
		headers []string
	}{
		"no-size": {squeeze(data, ""), nil},
		"short":   {packed[:len(packed)-20], nil},
		"longer":  {packed, []string{"Volume-Size", "1048576"}},
		"no-gzip": {"hello", nil},
	} {
		code, body := s.as(s.session, "PUT", "/v1/volumes/"+name, c.body, append(c.headers, "Content-Encoding", "gzip")...)
		if code != 400 || f.volume(name) != nil {
			t.Error(name, code, body, f.volume(name) != nil)
		}
	}
	// What is in use stays as it is.
	if code, _ := s.do("PUT", "/v1/volumes/web", "x"); code != 409 || !bytes.Equal(f.volume("web").data, data) {
		t.Error("an upload over a volume:", code)
	}
}

func TestDownloads(t *testing.T) {
	f := newFake()
	data := make([]byte, 3<<20+512)
	rand.Read(data[1<<20 : 1<<20+5000])
	rand.Read(data[3<<20:])
	f.volumes = []*fakeVolume{{"web", false, data, "web"}, {"old", false, data, ""}}
	s := start(t, f)
	unpack := func(body io.Reader) []byte {
		z, err := gzip.NewReader(body)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(z)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if code, body := s.do("GET", "/v1/volumes/web", ""); code != 409 || !strings.Contains(body, "in use") {
		t.Error(code, body)
	}
	for _, name := range []string{"old", "web"} {
		code, body := s.do("POST", "/v1/downloads", `{"name":"`+name+`"}`)
		path := strings.TrimSuffix(strings.TrimPrefix(body, `{"path":"`), `"}`)
		if code != 200 || !strings.HasPrefix(path, "/download/") {
			t.Fatal(code, body)
		}
		if code, _ := s.as("", "HEAD", path, ""); code != 405 {
			t.Error("HEAD used the address:", code)
		}
		resp := s.request("", "GET", path, "")
		if got := unpack(resp.Body); !bytes.Equal(got, data) || resp.Header.Get("Content-Disposition") != `attachment; filename="`+name+`.raw.gz"` {
			t.Error(name, resp.Header, len(got))
		}
		resp.Body.Close()
		if code, _ := s.as("", "GET", path, ""); code != 404 {
			t.Error("the address works twice:", code)
		}
	}
	if len(f.volumes) != 2 {
		t.Error("the clone of the download is still there")
	}
	var list []struct {
		Name, State string
		Done, Size  int64
	}
	s.get("/v1/downloads", &list)
	if len(list) != 2 || list[0].State != "done" || list[0].Done != int64(len(data)) || list[0].Size != int64(len(data)) {
		t.Errorf("%+v", list)
	}
	if code, _ := s.do("POST", "/v1/downloads", `{"name":"nothing"}`); code != 404 {
		t.Error(code)
	}
	if code, _ := s.as("", "GET", "/download/", ""); code != 404 {
		t.Error(code)
	}
}

func TestMachine(t *testing.T) {
	f := newFake()
	s := start(t, f)
	var m struct {
		Name    string
		Network struct {
			Address, MAC string
			Bits         int
		}
		Clock Clock
	}
	s.get("/v1/machine", &m)
	if m.Name != "QEMU virt" || m.Network.Address != "10.0.2.15" || m.Network.Bits != 24 || m.Network.MAC != "52:54:00:12:34:56" || m.Clock.Source != "server" {
		t.Errorf("%+v", m)
	}
	var warm struct{ Health *Health }
	if s.get("/v1/machine", &warm); warm.Health != nil {
		t.Errorf("health %+v without a sensor", warm.Health)
	}
	f.mu.Lock()
	f.health = map[string]any{"measured": true, "milli": 61200, "watched": true, "fan": map[string]any{"found": true, "percent": 49, "rpm": 3100},
		"warnings": []any{map[string]any{"problem": "too little voltage", "advice": "use another one", "now": true, "ago_s": 0}}}
	f.mu.Unlock()
	s.service.changed()
	s.get("/v1/machine", &warm)
	if h := warm.Health; h == nil || h.Milli != 61200 || h.Fan == nil || h.Fan.RPM != 3100 || len(h.Warnings) != 1 || !h.Warnings[0].Now {
		t.Errorf("health %+v", h)
	}
	if code, _ := s.do("GET", "/v1/machine/crash-log", ""); code != 404 {
		t.Error(code)
	}
	f.files["crash.log"] = "=== <script>\xff"
	s.service.changed()
	resp := s.request(s.session, "GET", "/v1/machine/crash-log", "")
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "=== <script>?\n" || resp.Header.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Errorf("%q %v", b, resp.Header)
	}
	if code, _ := s.do("DELETE", "/v1/machine/crash-log", ""); code != 200 || f.said() != "rm crash.log" {
		t.Error(code, f.said())
	}
	for _, what := range []string{"reboot", "poweroff"} {
		if code, _ := s.as("", "POST", "/v1/machine/"+what, ""); code != 401 || f.said() == what {
			t.Error("anybody can", what)
		}
		if code, _ := s.do("GET", "/v1/machine/"+what, ""); code != 405 {
			t.Error("a link can", what, code)
		}
		if code, _ := s.do("POST", "/v1/machine/"+what, ""); code != 200 || f.said() != what {
			t.Error(what, code, f.said())
		}
	}
}

// TestManyPages has more pages ask than the kernel should have to answer.
func TestManyPages(t *testing.T) {
	f := newFake()
	s := start(t, f)
	begin := time.Now()
	for range 200 {
		if code, _ := s.do("GET", "/v1/guests", ""); code != 200 {
			t.Fatal(code)
		}
	}
	if most := int(time.Since(begin)/freshFor) + 2; f.asked > most {
		t.Errorf("the kernel was asked %d times, not %d", f.asked, most)
	}
}

func TestConsoles(t *testing.T) {
	s := New(newFake().system())
	begun, end := make(chan bool), make(chan bool)
	h := s.Console(func(w http.ResponseWriter, r *http.Request) { begun <- true; <-end })
	for range maxConsoles {
		go h(nil, nil)
		<-begun
	}
	w := &recorder{header: http.Header{}}
	if h(w, nil); w.code != 503 {
		t.Error("another console:", w.code)
	}
	close(end)
}

type recorder struct {
	header http.Header
	code   int
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(code int)        { r.code = code }
func (r *recorder) Write(b []byte) (int, error) { return len(b), nil }

// TestSlowClient has clients that send or take nothing. They end, and others
// do not notice them.
func TestSlowClient(t *testing.T) {
	old := patience
	patience = 300 * time.Millisecond
	t.Cleanup(func() { patience = old })
	f := newFake()
	data := make([]byte, 48<<20)
	rand.Read(data)
	f.volumes = []*fakeVolume{{"big", false, data, ""}}
	s := start(t, f)
	ask := func(request string) net.Conn {
		c, err := tls.Dial("tcp", s.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		fmt.Fprintf(c, "%s\r\nHost: 127.0.0.1\r\nAuthorization: %s\r\n\r\n", request, s.session)
		return c
	}
	sends := ask("PUT /v1/volumes/part HTTP/1.1\r\nContent-Length: 2000000")
	takes := ask("GET /v1/volumes/big HTTP/1.1")
	if code, _ := s.do("GET", "/v1/machine", ""); code != 200 {
		t.Fatal(code)
	}
	sends.SetReadDeadline(time.Now().Add(10 * time.Second))
	if b, err := io.ReadAll(sends); err != nil || !strings.Contains(string(b), "400 Bad Request") {
		t.Errorf("the upload that does not go on: %v %q", err, b)
	}
	if f.volume("part") != nil {
		t.Error("half an upload stays")
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		f.mu.Lock()
		user := f.volume("big").user
		f.mu.Unlock()
		if user == "" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the download that nobody takes goes on")
		}
	}
	takes.Close()
}

func TestCertificate(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Now()
	a, err := Certificate(key, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := Certificate(key, a, now.AddDate(1, 0, 0)); !bytes.Equal(a, b) {
		t.Error("the certificate changes after a year")
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for _, c := range []struct {
		key *ecdsa.PrivateKey
		at  time.Time
	}{{other, now}, {key, now.AddDate(11, 0, 0)}, {key, now.AddDate(-1, 0, 0)}} {
		b, err := Certificate(c.key, a, c.at)
		if err != nil || bytes.Equal(a, b) {
			t.Error("the old certificate stays", c.at, err)
		}
		if cert, err := x509.ParseCertificate(b); err != nil || !c.key.PublicKey.Equal(cert.PublicKey) {
			t.Error("the new certificate is not good", err)
		}
	}
	if print := Fingerprint(a); !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(print) {
		t.Error(print)
	}
}

// TestScripts runs the tests of the pages, which are in TypeScript.
func TestScripts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run TypeScript")
	}
	tests, _ := filepath.Glob("../../web/tests/*.test.ts")
	if len(tests) == 0 {
		t.Fatal("no tests")
	}
	if out, err := exec.Command(node, append([]string{"--test"}, tests...)...).CombinedOutput(); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
}
