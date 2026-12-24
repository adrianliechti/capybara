// Package web is what a browser gets from the management service: the pages,
// whose sources are in the folder web of the project, and the requests behind
// them, which answer in JSON. guest/manager.go connects it to the kernel.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
)

const servicePort = 8443

// System is what the service needs from the kernel.
type System struct {
	State func(what int) ([]byte, error)                      // JSON, see kernel/state.go
	Run   func(line string) (string, error)                   // of the shell
	Store func(name string, body io.Reader, size int64) error // fills a new volume
	Open  func(name string) (Disk, error)                     // of a volume, for reading
}

type Disk interface {
	io.ReaderAt
	io.Closer
	Size() int64
}

type Service struct {
	sys       System
	sessions  sessions
	guesses   guesses
	downloads downloads
	consoles  chan struct{} // has as many entries as requests wait for output

	mu         sync.Mutex // for what follows
	machineNow recent[machineState]
	volumesNow recent[volumesState]
	files      map[string]configFile
}

func New(sys System) *Service {
	return &Service{sys: sys, consoles: make(chan struct{}, maxConsoles), files: map[string]configFile{}}
}

// refusal is an answer for people, who may not know the kernel's words.
type refusal struct {
	code int
	text string
}

func (r *refusal) Error() string { return r.text }

func refuse(code int, format string, args ...any) error {
	return &refusal{code, fmt.Sprintf(format, args...)}
}

// serve turns an error into the answer.
func serve(h func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if no := (*refusal)(nil); errors.As(err, &no) {
			http.Error(w, no.text, no.code)
		} else if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

func reply(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

func take(w http.ResponseWriter, r *http.Request, v any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return refuse(http.StatusBadRequest, "The request is not valid: %v", err)
	}
	return nil
}

// do runs a command of the shell that says nothing if it succeeds.
func (s *Service) do(format string, args ...any) error {
	defer s.changed()
	out, err := s.sys.Run(fmt.Sprintf(format, args...))
	if out = strings.TrimSpace(out); err == nil && out != "" {
		err = refuse(http.StatusConflict, "%s", plain(out))
	}
	return err
}

// plain says what the shell says in a sentence.
func plain(out string) string {
	out = strings.TrimPrefix(out, "error: ")
	switch out {
	case "disk full":
		return "There is not enough free space on the disk."
	case "too many entries":
		return "The disk has no room for another entry in its list. Remove one that you do not need."
	case "destination already exists":
		return "There already is something with this name."
	case "file not found":
		return "It does not exist any more."
	case "filesystem is read-only":
		return "The disk is read-only."
	case "disk I/O failed":
		return "The disk reports an error."
	case "no filesystem mounted":
		return "There is no disk with files of Capybara."
	}
	if out == "" {
		return "It did not work, and Capybara does not say why."
	}
	out = strings.ToUpper(out[:1]) + out[1:]
	if last := out[len(out)-1]; last != '.' && last != '!' && last != ')' {
		out += "."
	}
	return out
}

func (s *Service) register(api *http.ServeMux) {
	for pattern, h := range map[string]func(w http.ResponseWriter, r *http.Request) error{
		"GET /v1/session":              func(http.ResponseWriter, *http.Request) error { return nil },
		"DELETE /v1/session":           s.logOut,
		"GET /v1/guests":               s.listGuests,
		"POST /v1/guests":              s.createGuest,
		"PUT /v1/guests/{name}":        s.changeGuest,
		"DELETE /v1/guests/{name}":     s.removeGuest,
		"GET /v1/guests/{name}/log":    s.guestLog,
		"GET /v1/volumes":              s.listVolumes,
		"POST /v1/volumes":             s.createVolume,
		"PUT /v1/volumes/{name}":       s.putVolume,
		"GET /v1/volumes/{name}":       s.getVolume,
		"DELETE /v1/volumes/{name}":    s.removeVolume,
		"GET /v1/downloads":            s.listDownloads,
		"POST /v1/downloads":           s.allowDownload,
		"GET /v1/machine":              s.describeMachine,
		"GET /v1/machine/crash-log":    s.crashLog,
		"DELETE /v1/machine/crash-log": s.removeCrashLog,
		"POST /v1/machine/reboot":      s.power("reboot"),
		"POST /v1/machine/poweroff":    s.power("poweroff"),
	} {
		api.HandleFunc(pattern, serve(h))
	}
}

// "make web" fills the folder, with all but the pictures compressed.
//
//go:embed all:dist
var dist embed.FS

type page struct {
	data      []byte
	packed    bool // with gzip
	kind, tag string
}

func pages() map[string]page {
	list := map[string]page{}
	fs.WalkDir(dist, "dist", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		data, err := dist.ReadFile(name)
		sum := sha256.Sum256(data)
		at, packed := strings.CutSuffix(strings.TrimPrefix(name, "dist"), ".gz")
		kind := map[string]string{
			".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
			".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml", ".webp": "image/webp",
		}[path.Ext(at)]
		if at == "/index.html" {
			at = "/"
		}
		list[at] = page{data, packed, kind, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return err
	})
	return list
}

func (p *page) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-cache") // but it can ask if it is still the same
	h.Set("ETag", p.tag)
	h.Set("Content-Type", p.kind)
	h.Set("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == p.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if !p.packed {
		w.Write(p.data)
		return
	}
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.Write(p.data)
		return
	}
	h.Del("ETag") // which is that of the compressed page
	if z, err := gzip.NewReader(bytes.NewReader(p.data)); err == nil {
		io.Copy(w, z)
	}
}

// protect keeps a browser from doing more with an answer than the pages need.
// They load nothing from elsewhere and have no scripts or styles in the HTML,
// no other page can have them in a frame, and no text becomes HTML by mistake.
func protect(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; "+
		"base-uri 'none'; form-action 'none'; frame-ancestors 'none'; require-trusted-types-for 'script'; trusted-types 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
}

// Handler serves the pages to everybody, and api and the requests of the pages
// to those who have a session, for which they need the right password.
func (s *Service) Handler(right func(password string) (bool, error), api *http.ServeMux) http.Handler {
	s.register(api)
	list := pages()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protect(w.Header())
		w, done := beWaiting(w, r)
		defer done()
		if r.Method != "GET" && r.Method != "HEAD" {
			defer s.changed()
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			if r.Method == "POST" && r.URL.Path == "/v1/session" {
				serve(func(w http.ResponseWriter, r *http.Request) error { return s.logIn(w, r, right) })(w, r)
			} else if s.allow(w, r) {
				api.ServeHTTP(w, r)
			}
			return
		}
		if !localName(r.Host) {
			http.Error(w, "Open this page by the IP address of the machine, or by a name of your own network.", http.StatusMisdirectedRequest)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "This address only has pages.", http.StatusMethodNotAllowed)
			return
		}
		if id, ok := strings.CutPrefix(r.URL.Path, "/download/"); ok {
			serve(func(w http.ResponseWriter, r *http.Request) error { return s.download(w, r, id) })(w, r)
			return
		}
		if p, ok := list[r.URL.Path]; ok {
			p.serve(w, r)
		} else {
			http.Error(w, "There is no such page.", http.StatusNotFound)
		}
	})
}

// patience is how long a client may take nothing of an answer, or send nothing
// of its request. A volume can take hours, so there is no limit for all of it.
var patience = time.Minute

type waiting struct {
	http.ResponseWriter
	control *http.ResponseController
}

func beWaiting(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, func()) {
	c := http.NewResponseController(w)
	c.SetWriteDeadline(time.Time{}) // of the request before
	if r.Body != nil && r.Body != http.NoBody {
		r.Body = waitingBody{r.Body, c}
	}
	return &waiting{w, c}, func() { c.SetWriteDeadline(time.Now().Add(patience)) }
}

func (w *waiting) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *waiting) Write(b []byte) (int, error) {
	w.control.SetWriteDeadline(time.Now().Add(patience))
	n, err := w.ResponseWriter.Write(b)
	w.control.SetWriteDeadline(time.Time{})
	return n, err
}

type waitingBody struct {
	io.ReadCloser
	control *http.ResponseController
}

func (b waitingBody) Read(p []byte) (int, error) {
	b.control.SetReadDeadline(time.Now().Add(patience))
	n, err := b.ReadCloser.Read(p)
	b.control.SetReadDeadline(time.Time{})
	return n, err
}

// maxConsoles is how many requests can wait for the output of guests. Each
// looks for it many times a second.
const maxConsoles = 32

// Console limits the requests of a handler that waits for output.
func (s *Service) Console(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.consoles <- struct{}{}:
			defer func() { <-s.consoles }()
			h(w, r)
		default:
			http.Error(w, "Too many consoles are open. Close one of them.", http.StatusServiceUnavailable)
		}
	}
}
