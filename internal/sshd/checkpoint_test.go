package sshd

import (
	"bytes"
	"encoding/binary"
	"io"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Hold the writer until all workers have enqueued. Hold its syscall
// separately to check that no worker acknowledges an uncommitted write.
func TestCheckpointWorkers(t *testing.T) {
	for _, pages := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			const count = 8
			const instance = uintptr(19) << fs.HostInstanceShift
			start, release := make(chan struct{}, count), make(chan struct{})
			results := make(chan error, count)
			calls := 0
			size, step := 32768, 32768
			op, off := uintptr(fs.HostWrite), uint64(4096)
			if pages {
				size, step = 4096, 8192
				op, off = fs.HostWritePages, 0
			}
			store := files.FS(func(action uintptr, path string, at uint64, data []byte) (int, error) {
				calls++
				if action != op|instance || at != off || path != "/mnt/USB/f" {
					t.Errorf("wrong call %x %d %s", action, at, path)
				}
				for i := range count {
					if pages {
						if binary.LittleEndian.Uint64(data) != uint64(4096+i*step) {
							t.Error("offset", i)
						}
						data = data[8:]
					}
					if !bytes.Equal(data[:size], bytes.Repeat([]byte{byte(i)}, size)) {
						t.Error("data", i)
					}
					data = data[size:]
				}
				if len(data) != 0 {
					t.Error("trailing data")
				}
				start <- struct{}{}
				<-release
				if fail {
					return 0, syscall.EIO
				}
				if pages {
					return count * (size + 8), nil
				}
				return count * size, nil
			})
			f := &checkpointFile{File: files.File{FS: store.OnMount(19), Path: "/mnt/USB/f"}}
			f.writer.Lock()
			for i := range count {
				go func() {
					n, err := f.WriteAt(bytes.Repeat([]byte{byte(i)}, size), int64(4096+i*step))
					if !fail && n != size || fail && n != 0 {
						t.Errorf("count %d", n)
					}
					results <- err
				}()
			}
			deadline := time.Now().Add(10 * time.Second)
			for {
				f.queue.Lock()
				n := len(f.pending)
				f.queue.Unlock()
				if n == count {
					break
				}
				if time.Now().After(deadline) {
					f.writer.Unlock()
					close(release)
					t.Fatal("blocked", n)
				}
				runtime.Gosched()
			}
			f.writer.Unlock()
			select {
			case <-start:
			case <-time.After(10 * time.Second):
				close(release)
				t.Fatal("no write")
			}
			select {
			case <-results:
				close(release)
				t.Fatal("acknowledged before commit")
			default:
			}
			close(release)
			for range count {
				if err := <-results; fail && err != syscall.EIO || !fail && err != nil {
					t.Fatal("result", fail, err)
				}
			}
			if calls != 1 {
				t.Fatal("syscalls", calls)
			}
		}
	}
}

func TestCheckpointFallback(t *testing.T) {
	// Overlaps must be applied in arrival order. A planning refusal can
	// fall back to single requests. Short writes cannot be retried.
	for _, test := range []struct {
		name   string
		second int64
		err    error
		calls  int
	}{
		{"overlap", 3, nil, 2},
		{"gap", 5, nil, 2},
		{"unsupported", 4, syscall.EOPNOTSUPP, 3},
		{"full", 4, syscall.ENOSPC, 3},
		{"limit", 4, syscall.EFBIG, 3},
		{"partial", 4, io.ErrShortWrite, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			f := new(checkpointFile)
			f.FS = func(_ uintptr, _ string, off uint64, data []byte) (int, error) {
				calls++
				if len(data) == 4 {
					if test.err == io.ErrShortWrite {
						return 1, nil
					}
					return 0, test.err
				}
				if calls == test.calls && (off != uint64(test.second) || string(data) != "cd") {
					t.Error("out of order")
				}
				return len(data), nil
			}
			a, b := &positionedWrite{data: []byte("ab"), off: 2}, &positionedWrite{data: []byte("cd"), off: test.second}
			f.pending = []*positionedWrite{a, b}
			f.drain()
			if calls != test.calls || !a.done || !b.done {
				t.Fatal(calls, a, b)
			}
			if test.err == io.ErrShortWrite {
				if a.err != io.ErrShortWrite || b.err != io.ErrShortWrite || a.n != 0 || b.n != 0 {
					t.Fatal(a, b)
				}
			} else if a.n != 2 || b.n != 2 || a.err != nil || b.err != nil {
				t.Fatal(a, b)
			}
		})
	}
}
