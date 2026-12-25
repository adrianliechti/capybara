//go:build ignore

// The management service: HTTPS on one side, Capybara's private control call
// on the other. It is an ordinary process, and the kernel knows no HTTP.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/api"
	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	hostfs "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/password"
)

const (
	sysControl   = 0x4350
	controlList  = 0
	controlRun   = 1
	controlRead  = 2
	controlWrite = 3
	controlState = 4
)

func control(op, a uintptr, p []byte, b uintptr, q []byte) (int, uint64, error) {
	var pp, qp unsafe.Pointer
	if len(p) > 0 {
		pp = unsafe.Pointer(&p[0])
	}
	if len(q) > 0 {
		qp = unsafe.Pointer(&q[0])
	}
	var n, second uintptr
	var errno syscall.Errno
	switch op {
	case controlList:
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(qp), uintptr(len(q)), 0, 0, 0)
	case controlRun:
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(pp), uintptr(len(p)), uintptr(qp), uintptr(len(q)), a)
	case controlRead:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, b, uintptr(qp), uintptr(len(q)), uintptr(pp))
	case controlWrite:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, uintptr(pp), uintptr(len(p)), 0, uintptr(qp))
	case controlState:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, uintptr(qp), uintptr(len(q)), 0, 0)
	}
	if errno != 0 {
		return 0, 0, errno
	}
	return int(n), uint64(second), nil
}

func shell(line string) (string, error) {
	out := make([]byte, 64<<10)
	n, _, err := control(controlRun, 0, []byte(line), 0, out)
	return string(out[:n]), err
}

func shellAt(line, cwd string) (string, string, error) {
	if len(cwd) >= hostfs.HostPath || strings.IndexByte(cwd, 0) >= 0 {
		return "", cwd, syscall.EINVAL
	}
	dir := make([]byte, hostfs.HostPath)
	copy(dir, cwd)
	out := make([]byte, 64<<10)
	n, status, err := control(controlRun, uintptr(unsafe.Pointer(&dir[0])), []byte(line), 0, out)
	runtime.KeepAlive(dir)
	if err != nil {
		return "", cwd, err
	}
	if status != 0 {
		err = console.ErrCommand
	}
	return string(out[:n]), string(dir[:bytes.IndexByte(dir, 0)]), err
}

// quiet runs a command that says nothing if it succeeds.
func quiet(line string) error {
	out, err := shell(line)
	if err == nil && out != "" {
		err = errors.New(strings.TrimSpace(out))
	}
	return err
}

type guest struct {
	ID   int
	Name string
}

func guests() ([]guest, error) {
	const size = 88
	b := make([]byte, 64*size)
	n, _, err := control(controlList, 0, nil, 0, b)
	if err != nil {
		return nil, err
	}
	list := []guest{}
	for b = b[:n]; len(b) >= size; b = b[size:] {
		u := func(i int) uint64 { return binary.LittleEndian.Uint64(b[i*8:]) }
		list = append(list, guest{int(u(0)), strings.TrimRight(string(b[40:size]), "\x00")})
	}
	return list, nil
}

// find returns the process with a name. An id tells those of one name apart.
func find(name, id string) (guest, error) {
	list, err := guests()
	if err != nil {
		return guest{}, err
	}
	for _, g := range list {
		if g.Name == name && (id == "" || strconv.Itoa(g.ID) == id) {
			return g, nil
		}
	}
	return guest{}, fmt.Errorf("%s does not run", name)
}

// identity returns the certificate for a key that stays on the disk.
func identity() (tls.Certificate, error) {
	var key *ecdsa.PrivateKey
	text, err := shell("cat api.key")
	if err != nil {
		return tls.Certificate{}, err
	}
	if der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text)); err == nil {
		key, _ = x509.ParseECPrivateKey(der)
	}
	if key == nil {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return tls.Certificate{}, err
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return tls.Certificate{}, err
		}
		if err := quiet("write api.key " + base64.StdEncoding.EncodeToString(der)); err != nil {
			return tls.Certificate{}, err
		}
	}
	old, err := shell("cat api.cert")
	if err != nil {
		return tls.Certificate{}, err
	}
	der, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(old))
	cert, err := api.Certificate(key, der, time.Now())
	if err != nil {
		return tls.Certificate{}, err
	}
	if !bytes.Equal(cert, der) {
		if err := quiet("write api.cert " + base64.StdEncoding.EncodeToString(cert)); err != nil {
			return tls.Certificate{}, err
		}
	}
	// For somebody to compare with what the client shows.
	if err := quiet("write api.print " + api.Fingerprint(cert)); err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}, nil
}

func fail(w http.ResponseWriter, code int, err error) { http.Error(w, err.Error(), code) }

// A client following a particular timmy run can still fetch the last
// output after it disappears from the list of live guests. Capybara
// verifies the slot and the name on each read and write.
func consoleGuest(r *http.Request) (guest, []byte, error) {
	name, id := r.PathValue("name"), r.URL.Query().Get("id")
	if r.URL.Query().Has("follow") {
		n, err := strconv.Atoi(id)
		if err != nil || n <= 0 || len(name) == 0 || len(name) > 48 {
			return guest{}, nil, errors.New("invalid container")
		}
		key := make([]byte, 48)
		copy(key, name)
		return guest{n, name}, key, nil
	}
	g, err := find(name, id)
	return g, nil, err
}

func readConsole(w http.ResponseWriter, r *http.Request) {
	g, key, err := consoleGuest(r)
	if err != nil {
		fail(w, http.StatusNotFound, err)
		return
	}
	from, _ := strconv.ParseUint(r.URL.Query().Get("from"), 10, 64)
	b := make([]byte, 16<<10)
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		n, at, err := control(controlRead, uintptr(g.ID), key, uintptr(from), b)
		if err != nil {
			fail(w, http.StatusNotFound, fmt.Errorf("%s does not run any more", g.Name))
			return
		}
		if n > 0 || ^at <= 255 || time.Now().After(end) || r.Context().Err() != nil {
			w.Header().Set("Content-Type", "application/octet-stream")
			if ^at <= 255 {
				w.Header().Set("Next", "end")
				w.Header().Set("X-Capybara-Status", strconv.Itoa(int(^at)))
			} else {
				w.Header().Set("Next", strconv.FormatUint(max(from, at)+uint64(n), 10))
			}
			w.Write(b[:n])
			return
		}
	}
}

func writeConsole(w http.ResponseWriter, r *http.Request) {
	g, key, err := consoleGuest(r)
	if err != nil {
		fail(w, http.StatusNotFound, err)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	for len(b) > 0 {
		n, _, err := control(controlWrite, uintptr(g.ID), b, 0, key)
		if errors.Is(err, syscall.EAGAIN) {
			if r.Context().Err() != nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if err != nil {
			fail(w, http.StatusConflict, err)
			return
		}
		b = b[n:]
	}
}

// putImage stores a program that starts guests. The volume disappears again
// if the upload is incomplete.
func putImage(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if strings.ContainsAny(name, " /") || r.ContentLength <= 0 {
		fail(w, http.StatusBadRequest, errors.New("expected a volume name and a Content-Length"))
		return
	}
	if err := quiet(fmt.Sprintf("volume create-image %s %d", name, r.ContentLength)); err != nil {
		fail(w, http.StatusConflict, err)
		return
	}
	if err := store(name, r.Body, r.ContentLength); err != nil {
		quiet("volume rm " + name)
		fail(w, http.StatusInternalServerError, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func store(name string, body io.Reader, size int64) error {
	f, err := os.OpenFile("/dev/volume/"+name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	b := make([]byte, 256<<10)
	for at := int64(0); at < size; {
		n, err := io.ReadFull(body, b[:min(size-at, int64(len(b)))])
		if err != nil {
			return err
		}
		clear(b[n:])
		// A new volume reads as zeros, so those take no space.
		if !bytes.Equal(b[:n], zeros[:n]) {
			if _, err := f.WriteAt(b[:(n+511)&^511], at); err != nil {
				return err
			}
		}
		at += int64(n)
	}
	return syscall.Fdatasync(int(f.Fd()))
}

var zeros [256 << 10]byte

func state(what int) ([]byte, error) {
	b := make([]byte, 64<<10)
	n, _, err := control(controlState, uintptr(what), nil, 0, b)
	return b[:n], err
}

type disk struct {
	*os.File
	size int64
}

func (d disk) Size() int64 { return d.size }

func openVolume(name string) (api.Disk, error) {
	f, err := os.OpenFile("/dev/volume/"+name, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	return disk{f, info.Size()}, nil
}

// networkCommand runs the shell commands that wait for an answer from the
// network. The kernel's shell would make this service wait for itself.
func networkCommand(ctx context.Context, line string) ([]byte, bool) {
	args := strings.Fields(line)
	if len(args) == 0 || args[0] != "ping" && args[0] != "nslookup" && args[0] != "wget" {
		return nil, false
	}
	if len(args) != 2 {
		return []byte("usage: ping HOST, nslookup HOST or wget URL, which saves no file on this console\n"), true
	}
	var out bytes.Buffer
	if err := command(ctx, &out, args[0], args[1]); err != nil {
		fmt.Fprintf(&out, "%s: %v\n", args[0], err)
	}
	b := []byte{}
	for _, ch := range out.Bytes() { // like putRemote in the kernel
		if ch == '\n' || ch == '\t' || ch >= 32 && ch < 127 {
			b = append(b, ch)
		} else if ch != '\r' {
			b = append(b, '.')
		}
	}
	if len(b) == 0 || b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	return b, true
}

// right checks a password. The record can change while the service runs.
func right(text string) (bool, error) {
	record, err := shell("cat " + password.File)
	return err == nil && password.Check(record, text), err
}

func keyboard() (k password.Keyboard, err error) {
	b, err := state(0)
	if err == nil {
		err = json.Unmarshal(b, &struct{ Keyboard *password.Keyboard }{&k})
	}
	return k, err
}

func serve(port string) error {
	cert, err := identity()
	if err != nil {
		return err
	}
	site := api.New(api.System{Files: files.Control, State: state, Run: shell, Store: store, Open: openVolume})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/guests/{name}/start", func(w http.ResponseWriter, r *http.Request) {
		if g, err := find(r.PathValue("name"), ""); err == nil {
			fail(w, http.StatusConflict, fmt.Errorf("%s runs already", g.Name))
			return
		}
		out, err := shell("start " + r.PathValue("name"))
		if err != nil {
			fail(w, http.StatusBadRequest, err)
		} else if !strings.HasPrefix(out, "Started process ") {
			fail(w, http.StatusConflict, errors.New(strings.TrimSpace(out)))
		}
	})
	mux.HandleFunc("POST /v1/guests/{name}/stop", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		g, err := find(name, "")
		if err == nil {
			err = quiet(fmt.Sprintf("kill %d", g.ID))
		} else if _, number := strconv.Atoi(name); number != nil && quiet("kill "+name) == nil {
			err = nil // it was to start again
		}
		if err != nil {
			fail(w, http.StatusNotFound, err)
		}
	})
	mux.HandleFunc("GET /v1/guests/{name}/console", site.Console(readConsole))
	mux.HandleFunc("POST /v1/guests/{name}/console", writeConsole)
	mux.HandleFunc("PUT /v1/images/{name}", putImage)
	handleUpdates(mux)
	mux.HandleFunc("POST /v1/command", func(w http.ResponseWriter, r *http.Request) {
		line, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if err != nil {
			fail(w, http.StatusBadRequest, err)
			return
		}
		if out, ok := networkCommand(r.Context(), string(line)); ok {
			w.Write(out)
			return
		}
		out, cwd, err := shellAt(string(line), r.URL.Query().Get("cwd"))
		if errors.Is(err, console.ErrCommand) {
			w.Header().Set("X-Capybara-Status", "1")
		} else if err != nil {
			fail(w, http.StatusBadRequest, errors.New("expected one line of printable ASCII"))
			return
		}
		w.Header().Set("X-Capybara-Cwd", cwd)
		io.WriteString(w, out)
	})
	server := &http.Server{
		Handler:           site.Handler(right, mux),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		HTTP2:             &http.HTTP2Config{MaxConcurrentStreams: 64, SendPingTimeout: time.Minute, WriteByteTimeout: time.Minute},
	}
	ln, err := net.Listen("tcp4", ":"+port)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go serveSSH(ctx, site)
	fmt.Println("listening on port", port)
	return server.ServeTLS(ln, "", "")
}
