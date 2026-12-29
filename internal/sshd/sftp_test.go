package sshd

import (
	"errors"
	"io"
	"os"
	"syscall"
	"testing"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/pkg/sftp"
)

func TestExternalDirectoryBatches(t *testing.T) {
	const name = "/mnt/SHARE/many"
	const instance = 32
	names := []string{"z", "b", "a", "y", "x"}
	present := true
	h := transfer{func(op uintptr, path string, off uint64, b []byte) (int, error) {
		if path != name {
			t.Fatal(path)
		}
		stride := int(unsafe.Sizeof(fs.HostEntry{}))
		entries := unsafe.Slice((*fs.HostEntry)(unsafe.Pointer(&b[0])), len(b)/stride)
		switch op {
		case fs.HostList:
			return 0, syscall.EOVERFLOW
		case fs.HostStat:
			entries[0].Mode, entries[0].Instance = fs.HostDir, instance
			return 1, nil
		case fs.HostReadDir | instance<<fs.HostInstanceShift:
			if !present {
				return 0, os.ErrNotExist
			}
			if off >= uint64(len(names)) {
				return 0, nil
			}
			n := min(len(entries), len(names)-int(off))
			for i := range n {
				copy(entries[i].Name[:], names[int(off)+i])
			}
			return n, nil
		default:
			t.Fatalf("unexpected operation or mount instance %x", op)
			return 0, os.ErrInvalid
		}
	}}
	dir, err := h.Filelist(sftp.NewRequest("List", name))
	if err != nil {
		t.Fatal(err)
	}
	var batch [3]os.FileInfo
	for _, tc := range []struct {
		off, size, want int
		err             error
	}{{0, 2, 2, nil}, {2, 3, 3, nil}, {5, 3, 0, io.EOF}, {3, 3, 2, io.EOF}, {-1, 3, 0, os.ErrInvalid}, {0, 0, 0, nil}} {
		n, err := dir.ListAt(batch[:tc.size], int64(tc.off))
		if n != tc.want || !errors.Is(err, tc.err) {
			t.Fatalf("offset %d, size %d: got %d, %v", tc.off, tc.size, n, err)
		}
		for i := range n {
			if got := batch[i].Name(); got != names[tc.off+i] {
				t.Fatalf("entry %d: %q", tc.off+i, got)
			}
		}
	}
	present = false
	if n, err := dir.ListAt(batch[:], 2); n != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("continued on removed disk: %d, %v", n, err)
	}
}
