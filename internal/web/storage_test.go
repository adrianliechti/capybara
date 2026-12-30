package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	disk "github.com/adrianliechti/capybara/internal/fs"
)

// memory is a file service with whole files and folders, which are nil.
type memory map[string][]byte

func (m memory) call(op uintptr, name string, offset uint64, b []byte) (int, error) {
	old, ok := m[name]
	if op != disk.HostPut && op != disk.HostCreate && op != disk.HostMkdir && !ok && name != "/" {
		return 0, os.ErrNotExist
	}
	switch op {
	case disk.HostStat:
		e := (*disk.HostEntry)(unsafe.Pointer(&b[0]))
		*e = disk.HostEntry{Size: uint64(len(old))}
		if old == nil {
			e.Mode = disk.HostDir
		}
		return 1, nil
	case disk.HostPut, disk.HostCreate:
		if ok && op == disk.HostCreate {
			return 0, os.ErrExist
		}
		m[name] = append([]byte{}, b...)
	case disk.HostWrite:
		m[name] = append(old[:offset], b...)
	case disk.HostRead:
		return copy(b, old[min(offset, uint64(len(old))):]), nil
	case disk.HostMkdir:
		if ok {
			return 0, os.ErrExist
		}
		m[name] = nil
	case disk.HostUnlink, disk.HostRmdir:
		delete(m, name)
	case disk.HostRename, disk.HostReplace:
		to := strings.TrimRight(string(b), "\x00")
		if _, there := m[to]; there && op == disk.HostRename {
			return 0, os.ErrExist
		}
		m[to] = old
		delete(m, name)
	default:
		return 0, syscall.EINVAL
	}
	return len(b), nil
}

func withFiles(t *testing.T) (*client, *fake, memory) {
	c, f := setup(t)
	m := memory{}
	f.files = m.call
	c.logIn()
	return c, f, m
}

func body(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRun(t *testing.T) {
	c, f, m := withFiles(t)
	type volume = map[string]any
	run := func(name, text string, once bool, volumes ...volume) (int, string) {
		t.Helper()
		f.lines = nil
		code, out, _ := c.do("POST", "/api/run", body(map[string]any{"name": name, "text": text, "once": once, "volumes": volumes}))
		return code, out
	}
	code, out := run("shop", "run=nginx\nmount=data:/srv\n", false, volume{"name": "data", "mib": 1024})
	if code != 200 || strings.Join(f.lines, ",") != "volume create data 1024,start shop" || string(m["/shop.vm"]) != "run=nginx\nmount=data:/srv\n" {
		t.Fatal(code, out, f.lines, m)
	}
	for _, test := range []struct{ name, text, want string }{
		{"db", "run=nginx", "already is a workload db"},
		{"12", "run=nginx", "is no number"},
		{"a b", "run=nginx", "A name has"},
		{"new", "run=nginx memory=1", "Memory must be"},
		{"new", "what=ever", "Unknown key"},
	} {
		if code, out := run(test.name, test.text, false); code < 400 || !strings.Contains(out, test.want) || len(f.lines) != 0 {
			t.Errorf("%s: %d %q %v", test.name, code, out, f.lines)
		}
	}
	if code, out := run("new", "run=nginx", false, volume{"name": "other", "mib": 1}); code != 400 || len(f.lines) != 0 {
		t.Error(code, out, f.lines)
	}
	// One that does not start leaves nothing behind.
	f.fail = "start "
	if code, out := run("new", "run=nginx mount=x:/x", false, volume{"name": "x", "mib": 5}); code != 409 || out != "Port 80 is in use.\n" ||
		strings.Join(f.lines, ",") != "volume create x 5,start new,volume rm x" || len(m) != 1 {
		t.Error(code, out, f.lines, m)
	}
	f.fail = ""
	code, out = run("try", `run=nginx memory=512 cpus=2 forward=80:80 mount=x:/x:ro env=A=it's arg=echo arg=$HOME;"\`, true)
	want := `timmy run -d --name try -m 512m --cpus 2 -p 80:80 -v x:/x:ro -e "A=it's" -- nginx echo "$HOME;\"\\"`
	if code != 200 || len(f.lines) != 1 || f.lines[0] != want || len(m) != 1 {
		t.Errorf("%d %q\n%s\n%s", code, out, f.lines, want)
	}
	if code, _ := run("try", "run=nginx restart=on", true); code != 400 {
		t.Error("runs once, but again", code)
	}
}

func TestSettings(t *testing.T) {
	c, f, m := withFiles(t)
	m["/web.vm"] = []byte("run=nginx")
	put := func(name, text string) int {
		code, _, _ := c.do("PUT", "/api/settings/"+name, body(map[string]string{"text": text}))
		return code
	}
	if put("web", "run=redis") != 200 || string(m["/web.vm"]) != "run=redis" {
		t.Fatal(string(m["/web.vm"]))
	}
	if put("web", "run=") != 400 || put("app", "run=x") != 409 || put("none", "run=x") != 404 || string(m["/web.vm"]) != "run=redis" {
		t.Fatal("saved wrong settings")
	}
	if code, _, _ := c.do("DELETE", "/api/workload/db", ""); code != 409 {
		t.Fatal("removed one that runs", code)
	}
	if code, _, _ := c.do("DELETE", "/api/workload/web", ""); code != 200 || len(m) != 0 || len(f.lines) != 0 {
		t.Fatal(code, m, f.lines)
	}
}

func TestCompose(t *testing.T) {
	c, f, m := withFiles(t)
	f.reply = "Detached process 4 (shop).\n"
	start := func(path, text string) int {
		f.lines = nil
		code, _, _ := c.do("POST", "/api/compose", body(map[string]string{"path": path, "text": text}))
		return code
	}
	if start("/srv/shop/compose.yaml", "services: {}\n") != 200 || f.lines[0] != "timmy compose -f /srv/shop/compose.yaml up -d" || string(m["/srv/shop/compose.yaml"]) != "services: {}\n" {
		t.Fatal(f.lines, m)
	}
	if start("/srv/shop/compose.yaml", "") != 200 || string(m["/srv/shop/compose.yaml"]) != "services: {}\n" {
		t.Fatal("changed the file", m)
	}
	for _, path := range []string{"/none/compose.yaml", "/compose.yaml", "/a b/compose.yaml", "/a/-f", "/a/../../b", `/a/"b`} {
		if code := start(path, ""); code < 400 || len(f.lines) != 0 {
			t.Error(path, code, f.lines)
		}
	}
}

func TestVolumes(t *testing.T) {
	c, f, _ := withFiles(t)
	for _, test := range []struct{ method, path, body, want string }{
		{"POST", "volume", `{"name":"a","mib":7}`, "volume create a 7"},
		{"POST", "volume/clone", `{"from":"a","name":"/mnt/usb1/.volumes/b"}`, "volume clone a /mnt/usb1/.volumes/b"},
		{"DELETE", "volume?name=a", "", "volume rm a"},
		{"DELETE", "volume?name=a%20b", "", ""},
		{"POST", "volume", `{"name":"a 1 && rm","mib":7}`, ""},
		{"POST", "volume/clone", `{"from":"a","name":"b c"}`, ""},
		{"POST", "drive", `{"name":"usb","action":"unmount"}`, "disk unmount usb"},
		{"POST", "drive", `{"name":"usb","action":"format"}`, ""},
		{"POST", "drive", `{"name":"usb2","action":"mount"}`, ""},
	} {
		f.lines = nil
		code, out, _ := c.do(test.method, "/api/"+test.path, test.body)
		if got := strings.Join(f.lines, ","); got != test.want || (code == 200) != (test.want != "") {
			t.Errorf("%s: %d %q %q", test.path, code, got, out)
		}
	}
}

func TestFiles(t *testing.T) {
	c, _, m := withFiles(t)
	big := strings.Repeat("0123456789", 60000)
	if code, out, _ := c.do("PUT", "/api/file?path=/big", big); code != 200 || string(m["/big"]) != big || len(m) != 1 {
		t.Fatal(code, out, len(m))
	}
	if code, _, _ := c.do("PUT", "/api/file?path=/big", "x"); code != 409 || string(m["/big"]) != big {
		t.Fatal("replaced a file without asking", code)
	}
	if code, _, _ := c.do("PUT", "/api/file?path=/big&replace=1", "x"); code != 200 || string(m["/big"]) != "x" || len(m) != 1 {
		t.Fatal(code, m)
	}
	if code, _, _ := c.do("PUT", "/api/file?path=/none/x", "x"); code != 404 {
		t.Fatal(code)
	}
	ticket := func(path string) (int, string) {
		code, out, _ := c.do("POST", "/api/download", body(map[string]string{"path": path}))
		var v struct{ Ticket string }
		json.Unmarshal([]byte(out), &v)
		return code, v.Ticket
	}
	m["/big"] = []byte(big)
	_, id := ticket("/big")
	browser := client{t: t, url: c.url} // sends no session
	code, out, h := browser.do("GET", "/api/download/"+id, "")
	if code != 200 || out != big || h.Get("Content-Disposition") != "attachment; filename=big" || h.Get("Content-Length") != fmt.Sprint(len(big)) {
		t.Fatal(code, h)
	}
	if code, _, _ := browser.do("GET", "/api/download/"+id, ""); code != 404 {
		t.Fatal("a ticket is good for two", code)
	}
	if code, _ := ticket("/none"); code != 404 {
		t.Fatal(code)
	}
	_, id = ticket("/big")
	c.do("DELETE", "/api/session", "")
	if code, _, _ := browser.do("GET", "/api/download/"+id, ""); code != 404 {
		t.Fatal("a ticket outlives its session", code)
	}
	for _, call := range []string{"GET files", "GET storage", "GET text?path=/big", "PUT file?path=/y", "DELETE file?path=/big", "POST run", "POST download", "POST volume/import?name=x", "DELETE volume?name=x"} {
		method, path, _ := strings.Cut(call, " ")
		if code, _, _ := browser.do(method, "/api/"+path, "x"); code != 401 {
			t.Error(call, code)
		}
	}
}

func TestExplain(t *testing.T) {
	var no *refusal
	if err := explain(&os.PathError{Op: "transfer", Path: "x", Err: syscall.EBUSY}); !errors.As(err, &no) || no.text != "It is in use." {
		t.Fatal(err)
	}
	if explain(nil) != nil || explain(syscall.ENOTEMPTY).Error() != "The folder is not empty." {
		t.Fatal("wrong words")
	}
}
