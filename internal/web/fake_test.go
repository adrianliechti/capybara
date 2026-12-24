package web

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fake does what the kernel does with a few commands, as far as the service
// can tell.
type fake struct {
	mu      sync.Mutex
	files   map[string]string
	volumes []*fakeVolume
	running map[string]int // by name, the process
	logs    map[string]string
	lines   []string // that the shell got
	asked   int      // for the state
	free    uint64
	held    bool
	health  map[string]any // of a Raspberry Pi
}

type fakeVolume struct {
	name  string
	image bool
	data  []byte
	user  string
}

const secret = "correct horse battery"

func right(password string) (bool, error) { return password == secret, nil }

func newFake() *fake {
	return &fake{files: map[string]string{}, running: map[string]int{}, logs: map[string]string{}, free: 40 << 30}
}

func (f *fake) volume(name string) *fakeVolume {
	for _, v := range f.volumes {
		if v.name == name {
			return v
		}
	}
	return nil
}

func (f *fake) state(what int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if what == stateVolumes {
		list := []map[string]any{}
		for _, v := range f.volumes {
			list = append(list, map[string]any{"name": v.name, "image": v.image, "size": len(v.data), "used": len(v.data) / 2, "shared": len(v.data) / 4, "user": v.user})
		}
		return json.Marshal(map[string]any{"disks": []any{map[string]any{"disk": "", "volumes_ready": true, "total": uint64(64 << 30), "free": f.free, "files": 3 << 20, "volumes": list}}})
	}
	processes := []map[string]any{{"id": 1, "name": "api", "service": true, "ran": 900, "uptime": 4000, "memory": 30 << 20, "output": 30, "cpus": 1}}
	for name, id := range f.running {
		p := map[string]any{"id": id, "name": name, "ran": 5000, "uptime": 100, "memory": 300 << 20, "output": len(f.logs[name]), "cpus": 1}
		if strings.Contains(f.files[name+".vm"], "network=own") {
			p["network"] = map[string]any{"address": 0x0a000210}
		}
		processes = append(processes, p)
	}
	files, logs := []any{}, []string{}
	for name, text := range f.files {
		if base, ok := strings.CutSuffix(name, ".vm"); ok {
			files = append(files, map[string]any{"name": base, "size": len(text), "sum": crc32.ChecksumIEEE([]byte(text))})
		}
	}
	for name := range f.logs {
		logs = append(logs, name)
	}
	return json.Marshal(map[string]any{
		"name": "QEMU virt", "arch": "arm64", "built": 1766500000, "uptime": 4100, "cpus": 4, "memory": uint64(4 << 30), "memory_free": uint64(3 << 30), "bundled": []string{"mola", "timmy"},
		"clock":     map[string]any{"time": time.Now().Unix(), "synced": true, "synced_ago": 100, "server": "time.cloudflare.com"},
		"network":   map[string]any{"name": "VirtIO network", "mac": 0x525400123456, "address": 0x0a00020f, "mask": 0xffffff00, "gateway": 0x0a000202, "dns": 0x0a000203, "received": 1000, "sent": 900, "dropped": 0},
		"recovery":  map[string]any{"row": 0, "held": f.held, "watchdog": false, "log": len(f.files["crash.log"])},
		"health":    f.health,
		"drives":    []any{map[string]any{"name": "virtio", "bytes": uint64(64 << 30), "main": true}},
		"processes": processes, "waiting": []any{}, "logs": logs, "files": files,
	})
}

func (f *fake) run(line string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lines = append(f.lines, line)
	args := strings.Fields(line)
	switch {
	case args[0] == "cat":
		text, ok := f.files[args[1]]
		if !ok {
			return "error: file not found\n", nil
		}
		return text + "\n", nil
	case args[0] == "write":
		_, text, _ := strings.Cut(strings.TrimPrefix(line, "write "), " ")
		f.files[args[1]] = text
	case args[0] == "rm":
		delete(f.files, args[1])
	case args[0] == "log":
		return f.logs[args[1]] + "\n", nil
	case args[0] == "start":
		if strings.Contains(f.files[args[1]+".vm"], "disk=missing") {
			return "A disk of the configuration does not exist. See volume and disk.\n", nil
		}
		f.running[args[1]] = len(f.running) + 2
		return "Started process 2.\n", nil
	case args[0] == "volume" && args[1] == "create" || args[0] == "volume" && args[1] == "clone":
		var data []byte
		name := args[2]
		if args[1] == "create" {
			mib, err := strconv.Atoi(args[3])
			if err != nil {
				return "error: size must be 1 to 524288 MiB\n", nil
			}
			if uint64(mib)<<20 <= 64<<20 {
				data = make([]byte, mib<<20)
			}
		} else {
			name = args[3]
			if v := f.volume(args[2]); v != nil {
				data = slices.Clone(v.data)
			} else {
				return "error: file not found\n", nil
			}
		}
		if f.volume(name) != nil {
			return "error: destination already exists\n", nil
		}
		f.volumes = append(f.volumes, &fakeVolume{name: name, data: data})
	case args[0] == "volume" && args[1] == "rm":
		f.volumes = slices.DeleteFunc(f.volumes, func(v *fakeVolume) bool { return v.name == args[2] })
	case line == "reboot" || line == "poweroff":
	default:
		return "unknown command, try help\n", nil
	}
	return "", nil
}

func (f *fake) store(name string, body io.Reader, size int64) error {
	f.mu.Lock()
	v := f.volume(name)
	f.mu.Unlock()
	if _, err := io.ReadFull(body, v.data[:size]); err != nil {
		return err
	}
	return nil
}

type fakeDisk struct {
	*bytes.Reader
	close func()
}

func (d fakeDisk) Close() error { d.close(); return nil }

func (f *fake) open(name string) (Disk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.volume(name)
	if v == nil {
		return nil, os.ErrNotExist
	}
	if v.user != "" {
		return nil, &os.PathError{Op: "open", Path: name, Err: syscall.EBUSY}
	}
	v.user = "api"
	return fakeDisk{bytes.NewReader(v.data), func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		v.user = ""
	}}, nil
}

func (f *fake) system() System {
	return System{State: f.state, Run: f.run, Store: f.store, Open: f.open}
}

// said returns the last line that the shell got.
func (f *fake) said() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.lines) == 0 {
		return ""
	}
	return f.lines[len(f.lines)-1]
}

// site is a service with a session.
type site struct {
	*httptest.Server
	*fake
	t       *testing.T
	service *Service
	session string
}

func start(t *testing.T, f *fake) *site {
	t.Helper()
	s := &site{fake: f, t: t, service: New(f.system())}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/echo", func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	mux.HandleFunc("PUT /v1/echo", func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	mux.HandleFunc("POST /v1/command", func(w http.ResponseWriter, r *http.Request) {})
	s.Server = httptest.NewUnstartedServer(s.service.Handler(right, mux))
	s.EnableHTTP2 = true
	s.StartTLS()
	t.Cleanup(s.Close)
	s.session = s.logIn(false)
	return s
}

func (s *site) logIn(program bool) string {
	s.t.Helper()
	code, body := s.as("", "POST", "/v1/session", fmt.Sprintf(`{"password":%q,"program":%v}`, secret, program), "Content-Type", "application/json")
	var in struct{ Session string }
	if err := json.Unmarshal([]byte(body), &in); code != 200 || err != nil || len(in.Session) != 43 {
		s.t.Fatalf("no session: %d %q", code, body)
	}
	return "Session " + in.Session
}

func (s *site) request(authorization, method, path, body string, headers ...string) *http.Response {
	s.t.Helper()
	req, err := http.NewRequest(method, s.URL+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp
}

func (s *site) as(authorization, method, path, body string, headers ...string) (int, string) {
	s.t.Helper()
	resp := s.request(authorization, method, path, body, headers...)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return resp.StatusCode, strings.TrimSpace(string(b))
}

func (s *site) do(method, path, body string) (int, string) {
	s.t.Helper()
	return s.as(s.session, method, path, body)
}

// get reads JSON into v.
func (s *site) get(path string, v any) {
	s.t.Helper()
	code, body := s.do("GET", path, "")
	if err := json.Unmarshal([]byte(body), v); code != 200 || err != nil {
		s.t.Fatalf("%s: %d, %v in %s", path, code, err, body)
	}
}

// TestDemo shows the pages with invented guests, for work on them:
// WEB_DEMO=127.0.0.1:9443 go test -run TestDemo -timeout 0 ./internal/web
func TestDemo(t *testing.T) {
	at := os.Getenv("WEB_DEMO")
	if at == "" {
		t.Skip("for a browser only")
	}
	f := newFake()
	f.files["web.vm"] = "image=mola disk=web memory=512 forward=8080:80 autostart=on restart=on"
	f.files["database.vm"] = "image=mola disk=database memory=1024 cpus=2 network=own"
	f.files["test.vm"] = "image=mola disk=test"
	f.files["crash.log"] = "=== The kernel crashed on 2026-12-20 10:11:12 UTC, 300 s after its start. The console before:\nKernel panic: test\n"
	f.volumes = []*fakeVolume{{"mola", true, make([]byte, 58<<20), ""}, {"web", false, make([]byte, 64<<20), "web"}, {"test", false, make([]byte, 48<<20), ""}, {"database", false, make([]byte, 32<<20), "database"}}
	f.running["web"], f.running["database"] = 2, 3
	f.logs["web"] = "Debian GNU/Linux 13\r\nmola# "
	f.logs["test"] = "the end\r\n"
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	cert, err := Certificate(key, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/guests/{name}/console", func(w http.ResponseWriter, r *http.Request) {
		from, _ := strconv.Atoi(r.URL.Query().Get("from"))
		for range 150 {
			f.mu.Lock()
			text := f.logs[r.PathValue("name")]
			f.mu.Unlock()
			if len(text) > from {
				w.Header().Set("Next", strconv.Itoa(len(text)))
				io.WriteString(w, text[from:])
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		w.Header().Set("Next", strconv.Itoa(from))
	})
	mux.HandleFunc("POST /v1/guests/{name}/console", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.logs[r.PathValue("name")] += strings.ReplaceAll(string(b), "\r", "\r\nmola# ")
	})
	mux.HandleFunc("POST /v1/guests/{name}/start", func(w http.ResponseWriter, r *http.Request) { f.run("start " + r.PathValue("name")) })
	mux.HandleFunc("POST /v1/guests/{name}/stop", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.running, r.PathValue("name"))
	})
	server := &http.Server{Addr: at, Handler: New(f.system()).Handler(right, mux), TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}}
	fmt.Println("https://"+at, "with the password", secret)
	if err := server.ListenAndServeTLS("", ""); !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}
