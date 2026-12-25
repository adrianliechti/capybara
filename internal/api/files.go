package api

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"syscall"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
)

func fileProblem(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return refuse(http.StatusNotFound, "File or mount not found.")
	case errors.Is(err, fs.ErrPermission):
		return refuse(http.StatusForbidden, "Protected machine file.")
	case errors.Is(err, fs.ErrInvalid), errors.Is(err, syscall.ENAMETOOLONG):
		return refuse(http.StatusBadRequest, "Invalid path under /mnt.")
	case errors.Is(err, fs.ErrExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.EISDIR):
		return refuse(http.StatusConflict, "%s", err)
	}
	return err
}

func (s *Service) filesRequest(w http.ResponseWriter, r *http.Request) error {
	name, err := files.Path(r.URL.Query().Get("path"))
	if err != nil {
		return fileProblem(err)
	}
	f := s.sys.Files
	if f == nil {
		return refuse(http.StatusNotImplemented, "File access is unavailable.")
	}
	switch r.Method {
	case "PUT":
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, disk.HostPutLimit))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				return refuse(http.StatusRequestEntityTooLarge, "A single upload is limited to 16 MiB.")
			}
			return err
		}
		return fileProblem(f.Update(name, data, r.Header.Get("If-None-Match") == "*"))
	case "POST":
		_, err := f(disk.HostMkdir, name, 0, nil)
		return fileProblem(err)
	}
	info, err := f.Stat(name)
	if err != nil {
		return fileProblem(err)
	}
	if info.Directory {
		list, err := f.List(name)
		if err != nil {
			return fileProblem(err)
		}
		w.Header().Set("Capybara-Type", "directory")
		return reply(w, list)
	}
	if info.Volume != "" {
		return refuse(http.StatusConflict, "Use the volume API or capy export for a block volume.")
	}
	w.Header().Set("Capybara-Type", "file")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	if r.Method == "HEAD" {
		return nil
	}
	_, err = io.Copy(w, io.NewSectionReader(files.File{FS: f, Path: name}, 0, info.Size()))
	if err != nil {
		panic(http.ErrAbortHandler)
	} // the download has already started
	return nil
}
