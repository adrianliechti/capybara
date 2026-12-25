package sshd

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"syscall"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Only outstanding positioned writes on this open file can share an APFS
// checkpoint. There is no writeback timer or buffer left over at CLOSE.
// The server waits for every worker before closing the handle.
type checkpointFile struct {
	files.File
	queue   sync.Mutex
	pending []*positionedWrite
	writer  sync.Mutex
}

type positionedWrite struct {
	off  int64
	data []byte
	n    int
	err  error
	done bool
}

func (f *checkpointFile) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 || off > math.MaxInt64-int64(len(b)) {
		return 0, os.ErrInvalid
	}
	w := &positionedWrite{data: b, off: off}
	f.queue.Lock()
	f.pending = append(f.pending, w)
	first := len(f.pending) == 1
	f.queue.Unlock()
	if first {
		// Let runnable SFTP workers submit their packets on a single CPU.
		runtime.Gosched()
	}
	f.writer.Lock()
	if !w.done {
		f.drain()
	}
	f.writer.Unlock()
	return w.n, w.err
}

func (f *checkpointFile) ReadAt(b []byte, off int64) (int, error) {
	f.writer.Lock()
	defer f.writer.Unlock()
	f.drain()
	return f.File.ReadAt(b, off)
}

// The writer lock protects every result. A worker can only return after
// the syscall that covers its bytes, including both flushes, completes.
func (f *checkpointFile) drain() {
	f.queue.Lock()
	pending := f.pending
	f.pending = nil
	f.queue.Unlock()
	if len(pending) == 0 {
		return
	}
	if len(pending) > 1 && len(pending) <= fs.HostPageLimit && f.combine(pending) {
		return
	}
	for _, w := range pending {
		w.n, w.err = f.File.WriteAt(w.data, w.off)
		w.done = true
	}
}

func (f *checkpointFile) combine(pending []*positionedWrite) bool {
	// Sort a copy so overlapping writes and fallbacks retain arrival order.
	var slots [fs.HostPageLimit]*positionedWrite
	sorted := slots[:copy(slots[:], pending)]
	slices.SortFunc(sorted, func(a, b *positionedWrite) int {
		if a.off < b.off {
			return -1
		}
		if a.off > b.off {
			return 1
		}
		return 0
	})
	total, end := 0, sorted[0].off
	adjacent, pages := true, true
	for _, w := range sorted {
		if len(w.data) == 0 || w.off < end || len(w.data) > (256<<10)-total {
			return false
		}
		adjacent = adjacent && end == w.off
		pages = pages && len(w.data) == fs.HostPageSize && w.off%fs.HostPageSize == 0
		total += len(w.data)
		end = w.off + int64(len(w.data))
	}
	op, off := uintptr(fs.HostWrite), uint64(sorted[0].off)
	if !adjacent {
		if !pages {
			return false
		}
		op, off = fs.HostWritePages, 0
		total += 8 * len(sorted)
	}
	buf := make([]byte, 0, total)
	for _, w := range sorted {
		if !adjacent {
			buf = binary.LittleEndian.AppendUint64(buf, uint64(w.off))
		}
		buf = append(buf, w.data...)
	}
	n, err := f.FS(op, f.Path, off, buf)
	// These planning errors occur before any block is written. The
	// individual requests may still fit. Never retry an I/O error.
	if n == 0 && (errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EFBIG) || errors.Is(err, syscall.ENOSPC)) {
		return false
	}
	if err == nil && n != len(buf) {
		err = io.ErrShortWrite
	}
	for _, w := range pending {
		w.done, w.err = true, err
		if err == nil {
			w.n = len(w.data)
		}
	}
	return true
}
