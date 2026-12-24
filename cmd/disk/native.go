package main

import (
	"bytes"
	"debug/elf"
	"fmt"
	iofs "io/fs"
	"os"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Section headers are optional. Treat this as a convenience for packaging,
// independent of the kernel's checks on the program headers.
func printLibraries(data []byte) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return
	}
	defer f.Close()
	libs, err := f.ImportedLibraries()
	if err == nil {
		for _, name := range libs {
			fmt.Printf("needs %q\n", name)
		}
	}
}

// Copy a staged root in directory order. Links are guest data, including
// absolute symlinks. Never follow them to collect additional host files.
func packNative(d image, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	output, err := d.file.Stat()
	if err != nil {
		return err
	}
	v, err := mountFiles(d, true)
	if err != nil {
		return err
	}
	buf := make([]byte, 1<<20)
	err = iofs.WalkDir(root.FS(), ".", func(name string, entry iofs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		modified := uint64(info.ModTime().UnixNano())
		var result fs.Result
		switch {
		case info.IsDir():
			result = v.MakeDirectory([]byte(name))
			if result == fs.OK {
				var id int
				id, result = v.Directory([]byte(name))
				if result == fs.OK {
					result = v.SetAttributes(id, uint64(info.Mode().Perm()), modified)
				}
			}
		case info.Mode()&os.ModeSymlink != 0:
			target, err := root.Readlink(name)
			if err != nil {
				return err
			}
			result = v.Symlink([]byte(name), []byte(target), modified)
		case info.Mode().IsRegular():
			if os.SameFile(info, output) {
				return fmt.Errorf("place the output image outside %s", dir)
			}
			src, err := root.Open(name)
			if err != nil {
				return err
			}
			defer src.Close()
			return putFile(v, src, name, buf)
		default:
			return fmt.Errorf("%s: unsupported file type %s", name, info.Mode().Type())
		}
		if result != fs.OK {
			return fmt.Errorf("%s: %s", name, result)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return check(v)
}
