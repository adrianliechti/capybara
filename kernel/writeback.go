//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The store serializes all private mounts. Keep at most one
// contiguous overwrite across all of them until the next
// conflicting operation, sync, close, timer, or full buffer. No dirty
// data goes in reclaimable frames or reaches disk outside a WFS2 draft.
type writeWindow struct {
	area               []byte // mount buffer or one pinned frame
	frame              uint64 // zero when using the mount buffer
	disk               *appDisk
	id                 int
	offset, size, n    uint64
	modified, deadline uint64
}

// The caller holds the store lock. Keep the disk pinned across the
// entire commit, including waits that drop the kernel lock. On error
// do not retry a possibly committed write or acknowledge another sync.
func (s *volumeStore) commitWrites() {
	w := &s.pending
	if d := w.disk; d != nil {
		if why := d.writeFileData(w.id, w.offset, w.area[:w.n], w.size, w.modified); why != fs.OK {
			d.writeErr = fileError(why)
		}
		if w.frame != 0 && !frames.ReleaseBlock(w.frame) {
			panicText("write block not in use")
		}
		*w = writeWindow{}
	}
}

func (d *appDisk) syncWrites() uint64 {
	if d.writeback {
		d.lock()
		d.unlock()
	}
	return d.writeErr
}

// Only an eligible scalar write may continue a pending range. All
// other operations take the normal store lock, which commits first.
func (p *process) bufferedWrite(f *description, addr, n, at uint64, advance bool) uint64 {
	d, w := p.app.disk, &store.pending
	if advance {
		at = f.pos
	}
	aligned := n <= transferMax && (at|n)&pageMask == 0 && (at&blockMask)+n <= blockSize
	if w.disk != nil && (!aligned || w.disk != d || w.id != f.id || at != w.offset+w.n ||
		w.n+n > uint64(len(w.area)) || (w.offset&blockMask)+w.n+n > blockSize || at+n > w.size || counter() >= w.deadline) {
		store.commitWrites()
	}
	if d.writeErr != 0 {
		return d.writeErr
	}
	// A wait above may have allowed another thread to set O_APPEND.
	const syncFlags = 0x101000 // O_SYNC and O_DSYNC
	if !aligned || f.flags&(appendFile|directFile|syncFlags) != 0 || !p.stageWrite(f.id, addr, n, at) {
		// The ordinary path also handles partial progress on a bad page.
		store.commitWrites()
		return p.regularTransfer(f, addr, n, at, true, advance, f.flags&appendFile != 0)
	}
	if end := w.offset + w.n; w.n == uint64(len(w.area)) || end == w.size || end&blockMask == 0 {
		store.commitWrites()
		if d.writeErr != 0 {
			return d.writeErr
		}
	}
	if advance {
		f.pos = at + n
	}
	return n
}

// Both the entry and the source address are checked under the lock.
// No pointer to application memory survives a disk wait.
func (p *process) stageWrite(id int, addr, n, at uint64) bool {
	d, w := p.app.disk, &store.pending
	var size uint64
	if w.disk == nil {
		// Leave room for a fresh extent and for copies of outer
		// chunks shared with a volume clone. Near full, the normal
		// path reports space errors to the write that caused them.
		e, ok := d.Entry(id)
		if !ok || at+n > e.Size || d.Volume.ReadOnly() || d.ReadOnly() ||
			d.large.Free() < 2*fs.ChunkSize || store.Free() < 4*fs.ChunkSize {
			return false
		}
		size = e.Size
	}
	src := p.user(addr, n, vm.Read)
	if src == nil {
		return false
	}
	if w.disk == nil {
		w.disk, w.id, w.offset, w.size = d, id, at, size
		w.area = d.buffer
		// Five milliseconds from the first write, even on a busy stream.
		w.deadline = counter() + frequency()/200
		c := thisCPU()
		c.nextTimer = min(c.nextTimer, w.deadline)
		armTimer(c.nextTimer)
	}
	// The normal buffer is at least as large as a single eligible
	// write. Only borrow more space once a stream actually fills it.
	if w.frame == 0 && w.n+n == uint64(len(w.area)) {
		w.expand()
	}
	buffer.Copy(w.area[w.n:], src)
	w.n += n
	w.modified = fileTime()
	return true
}

// Borrow at most one frame across all private mounts. Leave the
// existing buffer in place near EOF, at a cache boundary or under
// pressure. Large drafts can require extra chunks in both maps,
// including copies of outer chunks still shared with a clone.
func (w *writeWindow) expand() {
	room := min(w.size-w.offset, blockSize-(w.offset&blockMask))
	if room <= uint64(len(w.area)) || frames.Free() < 96<<20 ||
		w.disk.large.Free() < 4*fs.ChunkSize || store.Free() < 8*fs.ChunkSize {
		return
	}
	if frame := frames.Block(); frame != 0 {
		area := physicalMemory(frame, blockSize)
		buffer.Copy(area, w.area[:w.n])
		w.frame, w.area = frame, area
	}
}
