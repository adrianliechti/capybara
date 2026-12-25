package sshd

import (
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/pkg/sftp"
)

// transfer handles ordinary files through the same checked paths as the
// management API. Never use the server process's own filesystem.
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
	switch {
	case errors.Is(err, os.ErrNotExist) && flags.Creat:
		err = h.Update(name, nil, true)
	case err != nil:
		return nil, err
	case e.IsDir():
		return nil, syscall.EISDIR
	case e.Volume != "":
		return nil, os.ErrPermission
	case flags.Creat && flags.Excl:
		return nil, os.ErrExist
	case flags.Trunc:
		_, err = h.FS(disk.HostResize, name, 0, nil)
	}
	if err != nil {
		return nil, err
	}
	f := files.File{FS: h.FS, Path: name}
	if flags.Append {
		return appendFile{f}, nil
	}
	return f, nil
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
	return &sftp.StatVFS{Bsize: disk.BlockSize, Frsize: disk.BlockSize, Blocks: s.Blocks, Bfree: s.Free, Bavail: s.Free, Files: s.Files, Ffree: s.FilesFree, Favail: s.FilesFree, Namemax: disk.MaxName}, nil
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
		if err != nil {
			return nil, err
		}
		return listing(entries), nil
	default:
		return nil, sftp.ErrSSHFxOpUnsupported
	}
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
