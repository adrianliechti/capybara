package sshd

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/pkg/sftp"
)

// transfer handles ordinary host files through the kernel's checked paths.
// Never use the server process's own filesystem.
type transfer struct{ files.FS }

func (h transfer) serve(channel io.ReadWriteCloser) error {
	s := sftp.NewRequestServer(channel, sftp.Handlers{
		FileGet: h, FilePut: h, FileCmd: h, FileList: h,
	}, sftp.WithStartDirectory(shell.Home))
	err := s.Serve()
	if err == io.EOF {
		return nil
	}
	return err
}

func (h transfer) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	return h.OpenFile(r)
}

func (h transfer) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	return h.OpenFile(r)
}

type appendFile struct{ files.File }

func (a appendFile) WriteAt(data []byte, _ int64) (int, error) {
	return a.FS(disk.HostAppend, a.Path, 0, data)
}

func (h transfer) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	flags := r.Pflags()
	if !flags.Write && (flags.Trunc || flags.Creat || flags.Append) {
		return nil, os.ErrPermission
	}
	name := r.Filepath
	e, err := h.Stat(name)
	if flags.Write && strings.HasSuffix(name, guest.Suffix) {
		config, problem := h.FS(disk.HostConfig, name, 0, nil)
		if problem != nil {
			return nil, problem
		}
		if config == 1 {
			switch {
			case errors.Is(err, os.ErrNotExist) && flags.Creat:
				return &settingsFile{fs: h.FS, name: name, exclusive: flags.Excl, appendOnly: flags.Append}, nil
			case err != nil:
				return nil, err
			case e.IsDir():
				return nil, syscall.EISDIR
			case flags.Creat && flags.Excl:
				return nil, os.ErrExist
			}
			f := &settingsFile{fs: h.FS, name: name, appendOnly: flags.Append}
			if !flags.Trunc {
				f.data, err = h.FS.ReadFile(name, guest.MaxConfig)
			}
			return f, err
		}
	}
	store := h.FS.OnMount(e.Instance)
	switch {
	case errors.Is(err, os.ErrNotExist) && flags.Creat:
		if strings.HasPrefix(name, guest.MountRoot) {
			parent, err := h.Stat(path.Dir(name))
			if err != nil {
				return nil, err
			}
			store = h.FS.OnMount(parent.Instance)
			e.GroupWrites = parent.GroupWrites
		}
		err = store.Update(name, nil, true)
	case err != nil:
		return nil, err
	case e.IsDir():
		return nil, syscall.EISDIR
	case e.Volume != "":
		return nil, os.ErrPermission
	case flags.Creat && flags.Excl:
		return nil, os.ErrExist
	case flags.Trunc:
		_, err = store(disk.HostResize, name, 0, nil)
	}
	if err != nil {
		return nil, err
	}
	f := files.File{FS: store, Path: name}
	if flags.Append {
		return appendFile{f}, nil
	}
	if flags.Write && e.GroupWrites {
		return &checkpointFile{File: f}, nil
	}
	return f, nil
}

// A guest file fits in a single host write. Validate the complete file
// at CLOSE, and discard interrupted uploads without changing the old file.
type settingsFile struct {
	mu                    sync.Mutex
	fs                    files.FS
	name                  string
	exclusive, appendOnly bool
	data                  []byte
	err                   error
}

func (f *settingsFile) TransferError(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

func (f *settingsFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.NewReader(f.data).ReadAt(p, off)
}

func (f *settingsFile) WriteAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.appendOnly {
		off = int64(len(f.data))
	}
	if off < 0 || off > guest.MaxConfig-int64(len(p)) {
		f.err = syscall.EFBIG
	}
	if f.err != nil {
		return 0, f.err
	}
	if end := int(off) + len(p); end > len(f.data) {
		f.data = append(f.data, make([]byte, end-len(f.data))...)
	}
	return copy(f.data[off:], p), nil
}

func (f *settingsFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if !guest.InstanceName([]byte(strings.TrimSuffix(path.Base(f.name), guest.Suffix))) {
		return os.ErrInvalid
	}
	var c guest.Config
	if why := c.Parse(f.data); why != "" {
		return errors.New(why)
	}
	return f.fs.Update(f.name, f.data, f.exclusive)
}

func (h transfer) PosixRename(r *sftp.Request) error {
	return h.Replace(r.Filepath, r.Target)
}

func (h transfer) Filecmd(r *sftp.Request) error {
	name := r.Filepath
	var op uintptr
	switch r.Method {
	case "Rename":
		return h.Rename(name, r.Target)
	case "Mkdir":
		op = disk.HostMkdir
	case "Rmdir":
		op = disk.HostRmdir
	case "Remove":
		op = disk.HostUnlink
	case "Setstat":
		flags, attr := r.AttrFlags(), r.Attributes()
		if attr == nil {
			return os.ErrInvalid
		}
		if flags.UidGid && (attr.UID != 0 || attr.GID != 0) {
			return sftp.ErrSSHFxOpUnsupported
		}
		if flags.Size {
			if _, err := h.FS(disk.HostResize, name, attr.Size, nil); err != nil {
				return err
			}
		}
		f, err := h.Stat(name)
		if err != nil || !flags.Permissions && !flags.Acmodtime {
			return err
		}
		mode, modified := uint64(f.Permissions), f.ModTime()
		if flags.Permissions {
			mode = uint64(attr.Mode)
		}
		if flags.Acmodtime {
			modified = time.Unix(int64(attr.Mtime), 0)
		}
		return h.Attributes(name, mode, modified)
	default:
		return sftp.ErrSSHFxOpUnsupported
	}
	_, err := h.FS(op, name, 0, nil)
	return err
}

func (h transfer) StatVFS(r *sftp.Request) (*sftp.StatVFS, error) {
	s, err := h.Space(r.Filepath)
	if err != nil {
		return nil, err
	}
	return &sftp.StatVFS{Bsize: disk.BlockSize, Frsize: disk.BlockSize, Blocks: s.Blocks, Bfree: s.Free, Bavail: s.Free, Files: s.Files, Ffree: s.FilesFree, Favail: s.FilesFree, Namemax: s.MaxName}, nil
}

func (h transfer) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	switch r.Method {
	case "Stat", "Lstat":
		f, err := h.Stat(r.Filepath)
		if err != nil {
			return nil, err
		}
		return listing{f}, nil
	case "List":
		entries, err := h.List(r.Filepath)
		if errors.Is(err, syscall.EOVERFLOW) {
			dir, err := h.Stat(r.Filepath)
			if err != nil {
				return nil, err
			}
			if !dir.Directory || dir.Instance == 0 {
				return nil, os.ErrNotExist
			}
			return externalDirectory{h.FS.OnMount(dir.Instance), r.Filepath}, nil
		}
		if err != nil {
			return nil, err
		}
		return listing(entries), nil
	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
}

// Large external directories can exceed the WFS2 entry limit. Read one
// SFTP batch at a time and never continue on a replacement disk.
type externalDirectory struct {
	fs   files.FS
	name string
}

func (l externalDirectory) ListAt(dst []os.FileInfo, off int64) (int, error) {
	if off < 0 {
		return 0, os.ErrInvalid
	}
	if len(dst) == 0 {
		return 0, nil
	}
	batch, err := l.fs.ReadDir(l.name, uint64(off), len(dst))
	if err != nil {
		return 0, err
	}
	return listing(batch).ListAt(dst, 0)
}

type listing []files.Entry

func (l listing) ListAt(dst []os.FileInfo, off int64) (int, error) {
	if off < 0 {
		return 0, os.ErrInvalid
	}
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := min(len(dst), len(l)-int(off))
	for i, e := range l[off : off+int64(n)] {
		dst[i] = e
	}
	if n < len(dst) {
		return n, io.EOF
	}
	return n, nil
}
