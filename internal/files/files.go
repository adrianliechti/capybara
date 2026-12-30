// Package files gives SFTP and the launchers a common view of ordinary
// host files. The kernel owns all disk access and path validation.
package files

import (
	"bytes"
	"encoding/binary"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	disk "github.com/adrianliechti/capybara/internal/fs"
)

// FS is one operation of the private file service.
type FS func(op uintptr, name string, offset uint64, data []byte) (int, error)

// Path resolves relative names from the main filesystem root. The kernel
// selects the disk for paths under /mnt.
func Path(name string) (string, error) {
	if strings.IndexByte(name, 0) >= 0 || strings.Contains("/"+name+"/", "/../") {
		return "", fs.ErrInvalid
	}
	name = path.Clean("/" + name)
	if len(name) >= disk.HostPath {
		return "", fs.ErrInvalid
	}
	return name, nil
}

type Entry struct {
	Instance    uint32      `json:"-"`
	GroupWrites bool        `json:"-"`
	Change      uint32      `json:"-"`
	ReadOnly    bool        `json:"-"`
	Base        string      `json:"name"`
	Bytes       int64       `json:"size"`
	Directory   bool        `json:"directory"`
	Volume      string      `json:"volume,omitempty"` // disk or image, metadata only
	Permissions fs.FileMode `json:"permissions"`
	Modified    int64       `json:"modified_ns"`
}

func (e Entry) Name() string       { return e.Base }
func (e Entry) Size() int64        { return e.Bytes }
func (e Entry) ModTime() time.Time { return time.Unix(0, e.Modified) }
func (e Entry) IsDir() bool        { return e.Directory }
func (e Entry) Sys() any           { return nil }
func (e Entry) Mode() fs.FileMode {
	if e.Volume != "" {
		return fs.ModeDevice
	}
	if e.Directory {
		return e.Permissions | fs.ModeDir
	}
	return e.Permissions
}

func (f FS) entries(op uintptr, name string, offset uint64, limit int) ([]Entry, error) {
	raw := make([]disk.HostEntry, limit)
	b := unsafe.Slice((*byte)(unsafe.Pointer(&raw[0])), limit*int(unsafe.Sizeof(raw[0])))
	n, err := f(op, name, offset, b)
	if err != nil {
		return nil, err
	}
	if n < 0 || n > limit {
		return nil, syscall.EIO
	}
	entries := make([]Entry, n)
	for i, o := range raw[:n] {
		entries[i] = Entry{
			Instance:    o.Instance,
			GroupWrites: o.GroupWrites,
			Change:      o.Change,
			ReadOnly:    o.Mode&disk.HostReadOnly != 0,
			Base:        string(bytes.TrimRight(o.Name[:], "\x00")), Bytes: int64(o.Size),
			Directory: o.Mode&disk.HostDir != 0, Permissions: fs.FileMode(o.Mode & 0777),
			Modified: int64(o.Modified),
		}
		if o.Mode&disk.HostImage != 0 {
			entries[i].Volume = "image"
		} else if o.Mode&disk.HostBlock != 0 {
			entries[i].Volume = "disk"
		}
	}
	return entries, nil
}

// OnMount binds further I/O on an open file to this mount's lifetime.
func (f FS) OnMount(instance uint32) FS {
	if instance == 0 {
		return f
	}
	return func(op uintptr, name string, offset uint64, data []byte) (int, error) {
		return f(op|uintptr(instance)<<disk.HostInstanceShift, name, offset, data)
	}
}

func (f FS) Stat(name string) (Entry, error) {
	list, err := f.entries(disk.HostStat, name, 0, 1)
	if err != nil {
		return Entry{}, err
	}
	if len(list) == 0 {
		return Entry{}, fs.ErrNotExist
	}
	list[0].Base = path.Base(name)
	return list[0], nil
}

func (f FS) List(name string) ([]Entry, error) {
	entries, err := f.entries(disk.HostList, name, 0, disk.MaxFiles+2) // .volumes and /mnt
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Base, b.Base) })
	return entries, err
}

// ReadDir continues a large external listing on a specific mount. Keep
// disk order so reading with different batch sizes gives the same entries.
func (f FS) ReadDir(name string, offset uint64, limit int) ([]Entry, error) {
	if limit <= 0 || limit > disk.MaxFiles+2 {
		return nil, fs.ErrInvalid
	}
	return f.entries(disk.HostReadDir, name, offset, limit)
}

// ReadFile is deliberately bounded, including when a file grows during
// the read. SFTP uses positioned reads for large files.
func (f FS) ReadFile(name string, limit int) ([]byte, error) {
	b := make([]byte, limit+1)
	n, err := f(disk.HostRead, name, 0, b)
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, syscall.EFBIG
	}
	return b[:n], nil
}

type File struct {
	FS   FS
	Path string
}

func (o File) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fs.ErrInvalid
	}
	n, err := o.FS(disk.HostRead, o.Path, uint64(off), b)
	if err == nil && n < len(b) {
		err = io.EOF
	}
	return n, err
}

func (o File) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fs.ErrInvalid
	}
	n, err := o.FS(disk.HostWrite, o.Path, uint64(off), b)
	if err == nil && n < len(b) {
		err = io.ErrShortWrite
	}
	return n, err
}

func (f FS) Rename(from, to string) error { return f.rename(disk.HostRename, from, to) }

func (f FS) Replace(from, to string) error { return f.rename(disk.HostReplace, from, to) }

func (f FS) rename(op uintptr, from, to string) error {
	dest, err := Path(to)
	if err != nil {
		return err
	}
	_, err = f(op, from, 0, append([]byte(dest), 0))
	return err
}

// Update replaces a file atomically, optionally requiring a new name.
func (f FS) Update(name string, body []byte, exclusive bool) error {
	op := uintptr(disk.HostPut)
	if exclusive {
		op = disk.HostCreate
	}
	if len(body) > disk.HostPutLimit {
		return syscall.EFBIG
	}
	_, err := f(op, name, 0, body)
	return err
}

// Attributes changes only the supported Unix permission bits and mtime.
func (f FS) Attributes(name string, mode uint64, modified time.Time) error {
	_, err := f(disk.HostAttrs, name, mode&0777, binary.LittleEndian.AppendUint64(nil, uint64(modified.UnixNano())))
	return err
}

// Space describes disk.BlockSize blocks. WFS2 ordinary files and thin
// block volumes draw from the same pool, so capacity can change.
type Space struct {
	Blocks, Free, Files, FilesFree, MaxName uint64
}

func (f FS) Space(name string) (Space, error) {
	var b [40]byte
	n, err := f(disk.HostSpace, name, 0, b[:])
	if err != nil {
		return Space{}, err
	}
	if n != len(b) {
		return Space{}, syscall.EIO
	}
	read := binary.LittleEndian.Uint64
	return Space{read(b[:]), read(b[8:]), read(b[16:]), read(b[24:]), read(b[32:])}, nil
}
