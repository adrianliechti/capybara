//go:build ignore

package main

import (
	"fmt"
	"io/fs"
	"path"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/virtiofs"
)

// Each bind gets a separate virtio-fs device rooted at its source. A single
// file gets a synthetic directory with just one entry, never its siblings.
type hostShare struct {
	store    files.FS
	root     string
	file, ro bool
}

func share(cfg *roomette.Config, m mount, i int) (string, []byte, error) {
	store := files.FS(files.Control)
	f, err := store.Stat(m.name)
	if err != nil {
		return "", nil, err
	}
	s := &hostShare{store: store, root: m.name, file: !f.IsDir(), ro: m.ReadOnly}
	tag := fmt.Sprintf("capy%d", i)
	cfg.Shares = append(cfg.Shares, roomette.Share{Tag: tag, FS: s})
	dir := fmt.Sprintf("/run/timmy-bind-%d", i)
	mode := "rw"
	if m.ReadOnly {
		mode = "ro"
	}
	info := fmt.Appendf(nil, "%s %s %s\n", tag, dir, mode)
	if s.file {
		dir += "/file"
	}
	return dir, info, nil
}

func (s *hostShare) resolve(name string, write bool) (string, error) {
	if write && s.ro {
		return "", syscall.EROFS
	}
	if !fs.ValidPath(name) {
		return "", syscall.EINVAL
	}
	if s.file {
		if name != "file" {
			return "", syscall.ENOENT
		}
		return s.root, nil
	}
	return path.Join(s.root, name), nil
}

func (s *hostShare) Stat(name string) (virtiofs.Attr, error) {
	if s.file && name == "." {
		return virtiofs.Attr{Mode: virtiofs.ModeDir | 0555}, nil
	}
	src, err := s.resolve(name, false)
	if err != nil {
		return virtiofs.Attr{}, err
	}
	f, err := s.store.Stat(src)
	if err != nil {
		return virtiofs.Attr{}, err
	}
	return virtiofs.Attr{Mode: virtiofs.Mode(f.Mode()), Size: uint64(f.Size()), Atime: f.ModTime(), Mtime: f.ModTime(), Ctime: f.ModTime()}, nil
}

func (s *hostShare) ReadDir(name string) ([]virtiofs.Entry, error) {
	if s.file && name == "." {
		return []virtiofs.Entry{{Name: "file", Mode: virtiofs.ModeRegular}}, nil
	}
	src, err := s.resolve(name, false)
	if err != nil {
		return nil, err
	}
	list, err := s.store.List(src)
	if err != nil {
		return nil, err
	}
	entries := make([]virtiofs.Entry, len(list))
	for i, f := range list {
		entries[i] = virtiofs.Entry{Name: f.Name(), Mode: virtiofs.Mode(f.Mode()) & virtiofs.ModeType}
	}
	return entries, nil
}

type shareFile struct {
	files.File
	writable bool
}

func (f *shareFile) WriteAt(b []byte, off int64) (int, error) {
	if !f.writable {
		return 0, syscall.EROFS
	}
	return f.File.WriteAt(b, off)
}
func (f *shareFile) Close() error { return nil }
func (f *shareFile) Sync() error  { return nil } // WFS2 commits every write

func (s *hostShare) Open(name string, flags virtiofs.OpenFlags) (virtiofs.File, error) {
	writable := flags.Access() != virtiofs.ReadOnly
	src, err := s.resolve(name, writable || flags&virtiofs.Truncate != 0)
	if err != nil {
		return nil, err
	}
	if flags&virtiofs.Truncate != 0 {
		_, err = s.store(disk.HostResize, src, 0, nil)
	} else {
		_, err = s.store.Stat(src)
	}
	if err != nil {
		return nil, err
	}
	return &shareFile{files.File{FS: s.store, Path: src}, writable}, nil
}

func (s *hostShare) Create(name string, flags virtiofs.OpenFlags, mode uint32, _ virtiofs.Owner) (virtiofs.File, error) {
	src, err := s.resolve(name, true)
	if err != nil {
		return nil, err
	}
	if err = s.store.Update(src, nil, true); err != nil {
		return nil, err
	}
	if err = s.store.Attributes(src, uint64(mode), time.Now()); err != nil {
		return nil, err
	}
	return &shareFile{files.File{FS: s.store, Path: src}, flags.Access() != virtiofs.ReadOnly}, nil
}

func (s *hostShare) Mkdir(name string, mode uint32, _ virtiofs.Owner) error {
	src, err := s.resolve(name, true)
	if err != nil {
		return err
	}
	if _, err = s.store(disk.HostMkdir, src, 0, nil); err != nil {
		return err
	}
	return s.store.Attributes(src, uint64(mode), time.Now())
}

func (s *hostShare) SetAttr(name string, f virtiofs.File, set virtiofs.SetAttr) error {
	src, err := s.resolve(name, true)
	if err != nil {
		return err
	}
	if set.UID != nil && *set.UID != 0 || set.GID != nil && *set.GID != 0 {
		return syscall.EPERM
	}
	if set.Size != nil {
		if _, err = s.store(disk.HostResize, src, *set.Size, nil); err != nil {
			return err
		}
	}
	if set.Mode == nil && set.Mtime == nil {
		return nil
	}
	info, err := s.store.Stat(src)
	if err != nil {
		return err
	}
	mode, modified := uint64(info.Mode().Perm()), info.ModTime()
	if set.Mode != nil {
		mode = uint64(*set.Mode)
	}
	if set.Mtime != nil {
		modified = *set.Mtime
	}
	return s.store.Attributes(src, mode, modified)
}
func (s *hostShare) Rename(name, to string, flags uint32) error {
	if flags&^virtiofs.RenameNoReplace != 0 {
		return syscall.ENOSYS
	}
	src, err := s.resolve(name, true)
	if err != nil {
		return err
	}
	dst, err := s.resolve(to, true)
	if err != nil {
		return err
	}
	if flags&virtiofs.RenameNoReplace != 0 {
		return s.store.Rename(src, dst)
	}
	return s.store.Replace(src, dst)
}
func (s *hostShare) remove(name string, op uintptr) error {
	src, err := s.resolve(name, true)
	if err != nil {
		return err
	}
	_, err = s.store(op, src, 0, nil)
	return err
}
func (s *hostShare) Unlink(name string) error                           { return s.remove(name, disk.HostUnlink) }
func (s *hostShare) Rmdir(name string) error                            { return s.remove(name, disk.HostRmdir) }
func (s *hostShare) Readlink(string) (string, error)                    { return "", syscall.EINVAL }
func (s *hostShare) Symlink(string, string, virtiofs.Owner) error       { return syscall.ENOSYS }
func (s *hostShare) Link(string, string) error                          { return syscall.ENOSYS }
func (s *hostShare) Mknod(string, uint32, uint32, virtiofs.Owner) error { return syscall.ENOSYS }
func (s *hostShare) StatFS() (virtiofs.StatFS, error) {
	space, err := s.store.Space(s.root)
	return virtiofs.StatFS{BlockSize: disk.BlockSize, NameLength: disk.MaxName, Blocks: space.Blocks, BlocksFree: space.Free, BlocksAvailable: space.Free, Files: space.Files, FilesFree: space.FilesFree}, err
}
