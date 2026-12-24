//go:build ignore

// The management service: HTTPS on one side, Capybara's private control call
// on the other. It is an ordinary process, and the kernel knows no HTTP.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	sysControl   = 0x4350
	controlList  = 0
	controlRun   = 1
	controlRead  = 2
	controlWrite = 3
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
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(pp), uintptr(len(p)), uintptr(qp), uintptr(len(q)), 0)
	case controlRead:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, b, uintptr(qp), uintptr(len(q)), 0)
	case controlWrite:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, uintptr(pp), uintptr(len(p)), 0, 0)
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

// quiet runs a command that says nothing if it succeeds.
func quiet(line string) error {
	out, err := shell(line)
	if err == nil && out != "" {
		err = errors.New(strings.TrimSpace(out))
	}
	return err
}

type guest struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	CPU    uint64 `json:"cpu_ms"`
	Memory uint64 `json:"memory_bytes"`
	Output uint64 `json:"output_bytes"`
	// Address is there if the guest has one of its own in the network.
	Address string `json:"address,omitempty"`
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
		g := guest{ID: int(u(0)), Name: strings.TrimRight(string(b[40:size]), "\x00"), CPU: u(1), Memory: u(2), Output: u(3)}
		if ip := uint32(u(4)); ip != 0 {
			g.Address = netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, ip))).String()
		}
		list = append(list, g)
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

// identity returns the certificate for a key that stays on the disk, and the
// hash of its public half.
func identity() (tls.Certificate, string, error) {
	var key *ecdsa.PrivateKey
	text, err := shell("cat api.key")
	if err != nil {
		return tls.Certificate{}, "", err
	}
	if der, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text)); err == nil {
		key, _ = x509.ParseECPrivateKey(der)
	}
	if key == nil {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return tls.Certificate{}, "", err
		}
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return tls.Certificate{}, "", err
		}
		if err := quiet("write api.key " + base64.StdEncoding.EncodeToString(der)); err != nil {
			return tls.Certificate{}, "", err
		}
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "Capybara"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	parsed, err := x509.ParseCertificate(cert)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	pin := sha256.Sum256(parsed.RawSubjectPublicKeyInfo)
	return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}, hex.EncodeToString(pin[:]), nil
}

func fail(w http.ResponseWriter, code int, err error) { http.Error(w, err.Error(), code) }

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func readConsole(w http.ResponseWriter, r *http.Request) {
	g, err := find(r.PathValue("name"), r.URL.Query().Get("id"))
	if err != nil {
		fail(w, http.StatusNotFound, err)
		return
	}
	from, _ := strconv.ParseUint(r.URL.Query().Get("from"), 10, 64)
	b := make([]byte, 16<<10)
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		n, at, err := control(controlRead, uintptr(g.ID), nil, uintptr(from), b)
		if err != nil {
			fail(w, http.StatusNotFound, fmt.Errorf("%s does not run any more", g.Name))
			return
		}
		if n > 0 || time.Now().After(end) || r.Context().Err() != nil {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Next", strconv.FormatUint(max(from, at)+uint64(n), 10))
			w.Write(b[:n])
			return
		}
	}
}

func writeConsole(w http.ResponseWriter, r *http.Request) {
	g, err := find(r.PathValue("name"), r.URL.Query().Get("id"))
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
		n, _, err := control(controlWrite, uintptr(g.ID), b, 0, nil)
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

// putVolume stores a compressed disk under a new name. Volume-Size has its
// size, which grows to whole MiB.
func putVolume(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	size, err := strconv.ParseInt(r.Header.Get("Volume-Size"), 10, 64)
	if strings.ContainsAny(name, " /") || err != nil || size <= 0 || size > 1<<40 || r.Header.Get("Content-Encoding") != "gzip" {
		fail(w, http.StatusBadRequest, errors.New("expected a volume name, Volume-Size and gzip"))
		return
	}
	data, err := gzip.NewReader(r.Body)
	if err != nil {
		fail(w, http.StatusBadRequest, err)
		return
	}
	if err := quiet(fmt.Sprintf("volume create %s %d", name, (size+1<<20-1)>>20)); err != nil {
		fail(w, http.StatusConflict, err)
		return
	}
	err = store(name, data, size)
	if err == nil {
		// The checksum is after the last byte.
		if n, end := data.Read(make([]byte, 1)); n != 0 || end != io.EOF {
			err = fmt.Errorf("the data does not end where it should: %v", end)
		}
	}
	if err != nil {
		quiet("volume rm " + name)
		fail(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

func getVolume(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	f, err := os.OpenFile("/dev/volume/"+name, os.O_RDWR, 0)
	switch {
	case errors.Is(err, syscall.EBUSY):
		fail(w, http.StatusConflict, fmt.Errorf("volume %s is in use, export a clone of it", name))
		return
	case err != nil:
		fail(w, http.StatusNotFound, fmt.Errorf("no volume %s", name))
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	size := info.Size()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Volume-Size", strconv.FormatInt(size, 10))
	// The parts of a gzip file can be compressed on their own. Most of a volume
	// is empty, so zeros are compressed only once.
	var hole bytes.Buffer
	z, _ := gzip.NewWriterLevel(&hole, gzip.BestSpeed)
	z.Write(zeros[:])
	z.Close()
	open := false // z has a part that is not complete
	b := make([]byte, len(zeros))
	for at := int64(0); at < size; {
		n := min(size-at, int64(len(b)))
		if _, err = f.ReadAt(b[:(n+511)&^511], at); err == nil {
			if n == int64(len(b)) && bytes.Equal(b, zeros[:]) {
				if open {
					err = z.Close()
					open = false
				}
				if err == nil {
					_, err = w.Write(hole.Bytes())
				}
			} else {
				if !open {
					z.Reset(w)
					open = true
				}
				_, err = z.Write(b[:n])
			}
		}
		if err != nil {
			panic(http.ErrAbortHandler) // the client sees that it is incomplete
		}
		at += n
	}
	if open {
		z.Close()
	}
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

func serve(port string) error {
	token, err := shell("cat api.token")
	if err != nil {
		return err
	}
	if token = strings.TrimSpace(token); len(token) != 32 {
		return errors.New("no token")
	}
	cert, pin, err := identity()
	if err != nil {
		return err
	}
	if err := quiet("write api.pin " + pin); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/guests", func(w http.ResponseWriter, r *http.Request) {
		list, err := guests()
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		reply(w, list)
	})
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
	mux.HandleFunc("GET /v1/guests/{name}/console", readConsole)
	mux.HandleFunc("POST /v1/guests/{name}/console", writeConsole)
	mux.HandleFunc("PUT /v1/images/{name}", putImage)
	mux.HandleFunc("PUT /v1/volumes/{name}", putVolume)
	mux.HandleFunc("GET /v1/volumes/{name}", getVolume)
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
		out, err := shell(string(line))
		if err != nil {
			fail(w, http.StatusBadRequest, errors.New("expected one line of printable ASCII"))
			return
		}
		io.WriteString(w, out)
	})
	want := sha256.Sum256([]byte("Bearer " + token))
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				time.Sleep(200 * time.Millisecond)
				http.Error(w, "wrong token", http.StatusUnauthorized)
				return
			}
			mux.ServeHTTP(w, r)
		}),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	ln, err := net.Listen("tcp4", ":"+port)
	if err != nil {
		return err
	}
	fmt.Println("listening on port", port)
	return server.ServeTLS(ln, "", "")
}
