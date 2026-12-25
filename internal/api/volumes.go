package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Resolve alternate UUID and mount names against this disk only. A
// duplicate UUID cannot select a disk, even when its label is unique.
func (d *DiskVolumes) selectedBy(key string) bool {
	if strings.HasPrefix(key, "by-uuid/") {
		return d.UUID != "" && !d.DuplicateUUID && key == "by-uuid/"+d.UUID
	}
	return key == d.Disk || key == "main" && d.Disk == ""
}

func (d *DiskVolumes) matches(input, full string) bool {
	if input == full {
		return true
	}
	key, vol := splitVolume(input)
	if vol == "" {
		return false
	}
	_, name := splitVolume(full)
	if name != vol {
		return false
	}
	return d.selectedBy(key)
}

func (c *Settings) needs(d DiskVolumes, v *Volume) bool {
	match := func(name string) bool { return d.matches(name, v.Name) }
	if v.Image {
		return match(c.Image)
	}
	return match(c.Files) || slices.ContainsFunc(c.Disks, match) || slices.ContainsFunc(c.Mounts, func(m string) bool {
		name, _, _ := strings.Cut(m, ":/")
		return match(name)
	})
}

func (s *Service) disks() ([]DiskVolumes, error) {
	v, err := s.volumes()
	if err != nil {
		return nil, err
	}
	list, err := s.guests()
	if err != nil {
		return nil, err
	}
	disks := slices.Clone(v.Disks)
	for i := range disks {
		d := &disks[i]
		d.Volumes = slices.Clone(d.Volumes)
		for j := range d.Volumes {
			o := &d.Volumes[j]
			if d.Disk != "" {
				o.Name = "/mnt/" + d.Disk + "/.volumes/" + o.Name
			}
			if o.User == "api" {
				o.User, o.Copied = "", true
			}
			o.Needed = []string{}
			for _, g := range list {
				if c := g.Settings; c != nil && c.needs(*d, o) {
					o.Needed = append(o.Needed, g.Name)
				}
			}
		}
		slices.SortFunc(d.Volumes, func(a, b Volume) int { return strings.Compare(a.Name, b.Name) })
	}
	return disks, nil
}

func (s *Service) volume(name string) (*Volume, error) {
	disks, err := s.disks()
	if err != nil {
		return nil, err
	}
	for _, d := range disks {
		for i := range d.Volumes {
			if d.matches(name, d.Volumes[i].Name) {
				return &d.Volumes[i], nil
			}
		}
	}
	return nil, refuse(http.StatusNotFound, "There is no volume %s.", name)
}

func (s *Service) listVolumes(w http.ResponseWriter, r *http.Request) error {
	disks, err := s.disks()
	if err != nil {
		return err
	}
	return reply(w, disks)
}

func (s *Service) createVolume(w http.ResponseWriter, r *http.Request) error {
	var in newDisk
	if err := take(w, r, &in); err != nil {
		return err
	}
	return in.make(s)
}

func (s *Service) removeVolume(w http.ResponseWriter, r *http.Request) error {
	v, err := s.volume(r.PathValue("name"))
	switch {
	case err != nil:
		return err
	case v.Copied:
		return refuse(http.StatusConflict, "The volume %s is being copied. Wait until that is done.", v.Name)
	case v.User != "":
		return refuse(http.StatusConflict, "The guest %s uses the volume %s. Stop it first.", v.User, v.Name)
	}
	return s.do("volume rm %s", r.PathValue("name"))
}

// putVolume stores a disk under a new name, as it is or compressed with gzip.
// The header Volume-Size has the size of a compressed one, unless the file
// comes from getVolume and has it inside. The size grows to whole MiB.
func (s *Service) putVolume(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if err := validVolume(name); err != nil {
		return err
	}
	size, body := r.ContentLength, io.Reader(r.Body)
	var packed *gzip.Reader
	if r.Header.Get("Content-Encoding") == "gzip" {
		var err error
		if packed, err = gzip.NewReader(r.Body); err != nil {
			return refuse(http.StatusBadRequest, "The file is not compressed with gzip, or it is damaged.")
		}
		body = packed
		if size, err = strconv.ParseInt(r.Header.Get("Volume-Size"), 10, 64); err != nil {
			if _, err := fmt.Sscanf(packed.Comment, sizeComment, &size); err != nil {
				return refuse(http.StatusBadRequest, "The compressed file does not say how large the disk is. Unpack it, and upload what is inside.")
			}
		}
	}
	if size <= 0 || size > 512<<30 {
		return refuse(http.StatusBadRequest, "A volume has 1 MiB to 512 GiB, and the request has to say its size.")
	}
	if err := s.do("volume create %s %d", name, (size+1<<20-1)>>20); err != nil {
		return err
	}
	err := s.sys.Store(name, body, size)
	if err == nil && packed != nil {
		// The checksum is after the last byte.
		if n, end := packed.Read(make([]byte, 1)); n != 0 || end != io.EOF {
			err = fmt.Errorf("the data does not end where it should: %v", end)
		}
	}
	if err != nil {
		s.do("volume rm %s", name)
		if errors.Is(err, syscall.ENOSPC) {
			return refuse(http.StatusInsufficientStorage, "The disk is full. The volume was not kept.")
		}
		return refuse(http.StatusBadRequest, "The upload did not complete, and the volume was not kept: %v", err)
	}
	return nil
}

const sizeComment = "Capybara volume of %d bytes"

func (s *Service) getVolume(w http.ResponseWriter, r *http.Request) error {
	return s.export(w, r.PathValue("name"), &download{})
}

// export writes a volume, compressed. A download with a clone takes one and
// removes it at the end, so the guest that has the volume can go on.
func (s *Service) export(w http.ResponseWriter, name string, d *download) error {
	if err := validVolume(name); err != nil {
		return err
	}
	source := name
	if d.clone {
		disk, _ := splitVolume(name)
		if source = "download." + strings.ToLower(rand.Text()[:8]); disk != "" {
			source = "/mnt/" + disk + "/.volumes/" + source
		}
		if err := s.do("volume clone %s %s", name, source); err != nil {
			return err
		}
		defer s.do("volume rm %s", source)
	}
	f, err := s.sys.Open(source)
	switch {
	case errors.Is(err, syscall.EBUSY):
		return refuse(http.StatusConflict, "volume %s is in use, export a clone of it", name)
	case errors.Is(err, syscall.EMFILE):
		return refuse(http.StatusServiceUnavailable, "Too many volumes are being copied. Wait until one of them is done.")
	case err != nil:
		return refuse(http.StatusNotFound, "no volume %s", name)
	}
	defer f.Close()
	size := f.Size()
	d.progress(0, size)
	h := w.Header()
	h.Set("Content-Type", "application/gzip")
	_, filename := splitVolume(name)
	h.Set("Content-Disposition", `attachment; filename="`+filename+`.raw.gz"`)
	h.Set("Volume-Size", strconv.FormatInt(size, 10))
	// The parts of a gzip file can be compressed on their own. The first has
	// only the size. Most of a volume is empty, so zeros are compressed once.
	var hole bytes.Buffer
	z, _ := gzip.NewWriterLevel(&hole, gzip.BestSpeed)
	z.Write(zeros[:])
	z.Close()
	out := bufio.NewWriterSize(w, 64<<10)
	z.Reset(out)
	z.Comment = fmt.Sprintf(sizeComment, size)
	open := true // z has a part that is not complete
	b := make([]byte, len(zeros))
	for at := int64(0); at < size && err == nil; {
		n := min(size-at, int64(len(b)))
		if _, err = f.ReadAt(b[:(n+511)&^511], at); err != nil {
			break
		}
		if n == int64(len(b)) && bytes.Equal(b, zeros[:]) {
			if open {
				err = z.Close()
				open = false
			}
			if err == nil {
				_, err = out.Write(hole.Bytes())
			}
		} else {
			if !open {
				z.Reset(out)
				open = true
			}
			_, err = z.Write(b[:n])
		}
		at += n
		d.progress(at, size)
	}
	if err == nil && open {
		err = z.Close()
	}
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		panic(http.ErrAbortHandler) // the client sees that it is incomplete
	}
	return nil
}

var zeros [256 << 10]byte

// A browser saves a file by itself if it opens an address, and cannot send its
// session along. A client can ask for a one-use address first.
type downloads struct {
	mu   sync.Mutex
	list []*download
}

type download struct {
	id    string
	clone bool

	name string

	mu    sync.Mutex
	state string    // allowed, running, done or failed
	since time.Time // of the last change of state
	done  int64
	size  int64
}

const (
	maxDownloads = 32
	useWithin    = time.Minute
)

func (d *download) progress(done, size int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.done, d.size = done, size
}

func (d *download) turn(state string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.state, d.since = state, time.Now()
}

// current also forgets those that nobody asked for, and those that ended a
// while ago.
func (l *downloads) current() []*download {
	l.list = slices.DeleteFunc(l.list, func(d *download) bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.state != running && time.Since(d.since) > useWithin
	})
	return l.list
}

func (s *Service) allowDownload(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name string `json:"name"`
	}
	if err := take(w, r, &in); err != nil {
		return err
	}
	v, err := s.volume(in.Name)
	if err != nil {
		return err
	}
	d := &download{id: rand.Text(), name: v.Name, clone: v.User != "" || v.Copied}
	d.turn("allowed")
	s.downloads.mu.Lock()
	defer s.downloads.mu.Unlock()
	if len(s.downloads.current()) >= maxDownloads {
		return refuse(http.StatusServiceUnavailable, "There are too many downloads. Wait a minute.")
	}
	s.downloads.list = append(s.downloads.list, d)
	return reply(w, map[string]string{"path": "/download/" + d.id})
}

func (s *Service) listDownloads(w http.ResponseWriter, r *http.Request) error {
	type item struct {
		Name  string `json:"name"`
		State string `json:"state"`
		Done  int64  `json:"done"`
		Size  int64  `json:"size"`
	}
	list := []item{}
	s.downloads.mu.Lock()
	defer s.downloads.mu.Unlock()
	for _, d := range s.downloads.current() {
		d.mu.Lock()
		list = append(list, item{d.name, d.state, d.done, d.size})
		d.mu.Unlock()
	}
	return reply(w, list)
}

func (s *Service) download(w http.ResponseWriter, r *http.Request, id string) error {
	if r.Method != "GET" {
		return refuse(http.StatusMethodNotAllowed, "This address is for a download.")
	}
	s.downloads.mu.Lock()
	var d *download
	for _, o := range s.downloads.current() {
		if o.id == id && o.state == "allowed" {
			d = o
			d.turn(running)
		}
	}
	s.downloads.mu.Unlock()
	if d == nil {
		return refuse(http.StatusNotFound, "This address worked once. Request a new download link.")
	}
	state := "failed"
	defer func() { d.turn(state) }()
	err := s.export(w, d.name, d)
	if err == nil {
		state = "done"
	}
	return err
}
