package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
)

func (s *Server) showStorage(w http.ResponseWriter) error {
	v, err := s.sys.Storage()
	if err != nil {
		return err
	}
	return writeJSON(w, v)
}

func (s *Server) changeVolume(w http.ResponseWriter, r *http.Request, route string) error {
	defer s.changed()
	if route == "DELETE volume" {
		name := r.URL.Query().Get("name")
		if !guest.VolumeName([]byte(name)) {
			return refuse(http.StatusBadRequest, "That is no volume.")
		}
		return s.quiet("volume rm " + name)
	}
	var in struct {
		newVolume
		From string
	}
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	if route == "POST volume" {
		return s.createVolume(in.newVolume)
	}
	if !guest.VolumeName([]byte(in.From)) || !guest.VolumeName([]byte(in.Name)) {
		return refuse(http.StatusBadRequest, "The name of a volume has 1 to 32 letters, digits, dots, dashes or underscores.")
	}
	return s.quiet("volume clone " + in.From + " " + in.Name)
}

// importVolume makes a volume of a file: a backup that the console made, a raw
// disk, or a program. It has no name before it is complete.
func (s *Server) importVolume(r *http.Request) error {
	q := r.URL.Query()
	name := q.Get("name")
	if !guest.VolumeName([]byte(name)) {
		return refuse(http.StatusBadRequest, "The name of a volume has 1 to 32 letters, digits, dots, dashes or underscores.")
	}
	if r.ContentLength <= 0 {
		return refuse(http.StatusLengthRequired, "The file is empty.")
	}
	head := make([]byte, 2)
	if _, err := io.ReadFull(r.Body, head); err != nil {
		return refuse(http.StatusBadRequest, "The file is empty.")
	}
	line := "volume import " + name
	if q.Get("program") != "" {
		line = "image import " + name
	}
	if head[0] == 0x1f && head[1] == 0x8b {
		line += " --gzip" // it knows the size of the disk
	} else {
		line += " " + strconv.FormatInt(r.ContentLength, 10)
	}
	defer s.changed()
	if err := s.sys.Volumes.Transfer(r.Context(), line, io.MultiReader(bytes.NewReader(head), r.Body), io.Discard); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return refuse(http.StatusConflict, "There already is a volume %s.", name)
		}
		return explain(err)
	}
	return nil
}

func (s *Server) changeDrive(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Name, Action string }
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	if in.Action != "mount" && in.Action != "unmount" {
		return refuse(http.StatusNotFound, "There is no such action.")
	}
	v, err := s.sys.Storage()
	if err != nil {
		return err
	}
	for _, d := range v.Drives {
		if d.Name == in.Name {
			// Both say what they did, so only an error counts.
			if out, err := s.sys.Run("disk " + in.Action + " " + d.Name); err != nil {
				return refuse(http.StatusConflict, "%s", plain(out, err))
			}
			return nil
		}
	}
	return refuse(http.StatusNotFound, "This drive is gone.")
}

// explain says in a sentence why the file service refused something.
func explain(err error) error {
	if err == nil {
		return nil
	}
	if no := (*refusal)(nil); errors.As(err, &no) {
		return err
	}
	for _, x := range []struct {
		err  error
		code int
		text string
	}{
		{fs.ErrNotExist, http.StatusNotFound, "There is no such file or folder."},
		{syscall.ENOTEMPTY, http.StatusConflict, "The folder is not empty."},
		{fs.ErrExist, http.StatusConflict, "There already is something with this name."},
		{fs.ErrPermission, http.StatusForbidden, "Capybara protects this file or folder."},
		{syscall.EBUSY, http.StatusConflict, "It is in use."},
		{syscall.ENOSPC, http.StatusInsufficientStorage, "The disk is full."},
		{syscall.EROFS, http.StatusConflict, "This disk is read-only."},
		{syscall.EFBIG, http.StatusRequestEntityTooLarge, "The file is too large."},
		{syscall.EISDIR, http.StatusConflict, "That is a folder."},
		{syscall.ENOTDIR, http.StatusConflict, "That is not a folder."},
		{fs.ErrInvalid, http.StatusBadRequest, "The name or the content is not valid."},
	} {
		if errors.Is(err, x.err) {
			return refuse(x.code, "%s", x.text)
		}
	}
	return refuse(http.StatusConflict, "%s", plain(err.Error(), nil))
}

func pathOf(r *http.Request) (string, error) {
	name, err := files.Path(r.URL.Query().Get("path"))
	return name, explain(err)
}

const maxEntries = 1000

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) error {
	name, err := pathOf(r)
	if err != nil {
		return err
	}
	list, err := s.sys.Files.List(name)
	if errors.Is(err, syscall.EOVERFLOW) { // of an external disk
		dir, problem := s.sys.Files.Stat(name)
		if problem != nil {
			return explain(problem)
		}
		list, err = s.sys.Files.OnMount(dir.Instance).ReadDir(name, 0, maxEntries+1)
	}
	if err != nil {
		return explain(err)
	}
	more := len(list) > maxEntries
	if more {
		list = list[:maxEntries]
	}
	return writeJSON(w, map[string]any{"path": name, "entries": append([]files.Entry{}, list...), "more": more})
}

func (s *Server) showText(w http.ResponseWriter, r *http.Request) error {
	name, err := pathOf(r)
	if err != nil {
		return err
	}
	b, err := s.sys.Files.ReadFile(name, maxText)
	if err != nil {
		return explain(err)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, err = w.Write(b)
	return err
}

func (s *Server) removeFile(r *http.Request) error {
	name, err := pathOf(r)
	if err != nil {
		return err
	}
	e, err := s.sys.Files.Stat(name)
	if err != nil {
		return explain(err)
	}
	op := uintptr(disk.HostUnlink)
	if e.Directory {
		op = disk.HostRmdir
	}
	defer s.changed() // it can be the settings of a workload
	_, err = s.sys.Files.OnMount(e.Instance)(op, name, 0, nil)
	return explain(err)
}

func (s *Server) makeFolder(r *http.Request) error {
	name, err := pathOf(r)
	if err != nil {
		return err
	}
	_, err = s.sys.Files(disk.HostMkdir, name, 0, nil)
	return explain(err)
}

// upload writes a file under another name first, so that an interrupted one
// leaves the old file as it was.
func (s *Server) upload(r *http.Request) error {
	name, err := pathOf(r)
	if err != nil {
		return err
	}
	return s.store(r, name, r.URL.Query().Get("replace") != "")
}

func (s *Server) store(r *http.Request, name string, replace bool) error {
	if r.ContentLength < 0 {
		return refuse(http.StatusLengthRequired, "The size of the file is missing.")
	}
	if e, err := s.sys.Files.Stat(name); err == nil && (!replace || e.Directory) {
		return refuse(http.StatusConflict, "There already is a %s.", path.Base(name))
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return explain(err)
	}
	dir, err := s.sys.Files.Stat(path.Dir(name))
	if err != nil {
		return explain(err)
	}
	store := s.sys.Files.OnMount(dir.Instance)
	var number [6]byte
	rand.Read(number[:])
	part := path.Join(path.Dir(name), ".upload-"+hex.EncodeToString(number[:]))
	if err := store.Update(part, nil, true); err != nil {
		return explain(err)
	}
	done := false
	defer func() {
		if !done {
			store(disk.HostUnlink, part, 0, nil)
		}
	}()
	n, err := io.CopyBuffer(onlyWriter{io.NewOffsetWriter(files.File{FS: store, Path: part}, 0)}, io.LimitReader(r.Body, r.ContentLength), make([]byte, 256<<10))
	if err != nil {
		return explain(err)
	}
	if n != r.ContentLength {
		return refuse(http.StatusBadRequest, "The file did not arrive completely.")
	}
	if replace {
		err = store.Replace(part, name)
	} else {
		err = store.Rename(part, name)
	}
	done = err == nil
	s.changed()
	return explain(err)
}

type onlyWriter struct{ io.Writer }

// A browser saves a large file only from an address, and that request has no
// header with the session. So the page asks for a ticket first, which is good
// for one download that begins soon.
type ticket struct {
	session      string
	path, volume string
	until        time.Time
}

const (
	ticketTime = time.Minute
	maxTickets = 64
)

func (s *Server) offer(w http.ResponseWriter, r *http.Request, session string) error {
	var in struct{ Path, Volume string }
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	t := ticket{session: session, volume: in.Volume, until: time.Now().Add(ticketTime)}
	if in.Volume != "" {
		if !guest.VolumeName([]byte(in.Volume)) {
			return refuse(http.StatusBadRequest, "That is no volume.")
		}
	} else {
		name, err := files.Path(in.Path)
		if err != nil {
			return explain(err)
		}
		e, err := s.sys.Files.Stat(name)
		if err != nil {
			return explain(err)
		}
		if e.Directory || e.Volume != "" {
			return refuse(http.StatusConflict, "Only a file can be downloaded.")
		}
		t.path = name
	}
	var number [32]byte
	rand.Read(number[:])
	id := base64.RawURLEncoding.EncodeToString(number[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, o := range s.tickets {
		if time.Now().After(o.until) {
			delete(s.tickets, key)
		}
	}
	if len(s.tickets) >= maxTickets {
		return refuse(http.StatusServiceUnavailable, "Too many downloads wait to begin.")
	}
	s.tickets[id] = t
	return writeJSON(w, map[string]string{"ticket": id})
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, id string) error {
	now := time.Now()
	s.mu.Lock()
	t, ok := s.tickets[id]
	delete(s.tickets, id)
	s.mu.Unlock()
	if !ok || now.After(t.until) || !s.sessions.valid(t.session, now) {
		return refuse(http.StatusNotFound, "This download is over. Start it again in the console.")
	}
	out := &attachment{w: w, c: http.NewResponseController(w), size: -1}
	var err error
	if t.volume != "" {
		out.name = path.Base(t.volume) + ".gz"
		// A clone has the volume as it is now, also while a workload uses it.
		err = s.sys.Volumes.Transfer(r.Context(), "volume export "+t.volume+" --clone --gzip", nil, out)
	} else {
		out.name = path.Base(t.path)
		err = s.sendFile(r.Context(), t.path, out)
	}
	if err != nil && out.begun {
		panic(http.ErrAbortHandler) // so that the browser knows it is not complete
	}
	return explain(err)
}

func (s *Server) sendFile(ctx context.Context, name string, out *attachment) error {
	e, err := s.sys.Files.Stat(name)
	if err != nil {
		return err
	}
	out.size = e.Bytes
	if e.Bytes == 0 {
		out.begin()
		return nil
	}
	f := files.File{FS: s.sys.Files.OnMount(e.Instance), Path: name}
	b := make([]byte, 256<<10)
	for at := int64(0); at < e.Bytes; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.ReadAt(b[:min(int64(len(b)), e.Bytes-at)], at)
		if n == 0 {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF // somebody made it shorter
			}
			return err
		}
		if _, err := out.Write(b[:n]); err != nil {
			return err
		}
		at += int64(n)
	}
	return nil
}

// attachment writes the headers only once there is something to send, so that
// an earlier error can still be the answer.
type attachment struct {
	w     http.ResponseWriter
	c     *http.ResponseController
	name  string
	size  int64
	begun bool
}

func (a *attachment) begin() {
	h := a.w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": a.name}))
	if a.size >= 0 {
		h.Set("Content-Length", strconv.FormatInt(a.size, 10))
	}
	a.begun = true
}

func (a *attachment) Write(b []byte) (int, error) {
	if !a.begun {
		a.begin()
	}
	a.c.SetWriteDeadline(time.Now().Add(writePatience))
	return a.w.Write(b)
}
