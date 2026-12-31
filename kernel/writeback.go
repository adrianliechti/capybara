//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// One contiguous range per file. Keep at most one block dirty across
// all private mounts. No dirty data goes in reclaimable frames or
// reaches disk outside a WFS2 draft.
type writeWindow struct {
	area               []byte
	disk               *appDisk
	id                 int
	offset, size, n    uint64 // original size until commit
	modified, deadline uint64
}

func (s *volumeStore) window(d *appDisk, id int) *writeWindow {
	for i := range s.windows {
		if w := &s.windows[i]; w.disk == d && w.id == id {
			return w
		}
	}
	return nil
}

// The caller holds the store lock across all disk waits. Never retry
// an ambiguous commit or acknowledge further writes on a failed mount.
func (s *volumeStore) commitWindow(w *writeWindow) {
	d := w.disk
	if d.writeErr == 0 {
		if why := d.writeFileData(w.id, w.offset, w.area[:w.n], w.size, w.modified, false); why != fs.OK {
			d.writeErr = fileError(why)
		}
	}
	*w = writeWindow{}
	if s.pending == w {
		s.pending = nil
		for i := range s.windows {
			next := &s.windows[i]
			if next.disk != nil && (s.pending == nil || next.deadline < s.pending.deadline) {
				s.pending = next
			}
		}
	}
	s.releaseUnusedFrame()
}

func (s *volumeStore) releaseUnusedFrame() {
	if s.pending == nil && s.writeFrame != 0 {
		if !frames.ReleaseBlock(s.writeFrame) {
			panicText("write block not in use")
		}
		s.writeFrame = 0
	}
}

func (s *volumeStore) commitWrites() {
	for s.pending != nil {
		s.commitWindow(s.pending)
	}
}

// A read of one file can overlap buffered writes to another. For
// instance, a database reads pages while appending to its journal.
// Free the mount's transfer buffer before reading into it.
func (d *appDisk) lockRead(id int) {
	if !d.writeback {
		d.lock()
		return
	}
	d.lockAndSync(id)
	if w := store.pending; w != nil && w.disk == d && store.writeFrame == 0 && !store.growWindow() {
		store.commitWindow(w)
	}
}

func (d *appDisk) lockAndSync(id int) {
	store.acquire()
	if w := store.window(d, id); w != nil {
		store.commitWindow(w)
	}
}

func (d *appDisk) syncFile(id int) uint64 {
	if d.writeback {
		d.lockAndSync(id)
		store.Unlock()
	}
	return d.writeErr
}

func (d *appDisk) syncWrites() uint64 {
	if d.writeback {
		d.lock()
		d.unlock()
	}
	return d.writeErr
}

// Return with the store locked. A zero result asks the caller to use
// the synchronous path, which needs the mount buffer for its own I/O.
func (p *process) lockWrite(f *description, addr, count, at uint64, vector, advance, atEnd bool) uint64 {
	d := p.app.disk
	const syncFlags = 0x101000 // O_SYNC includes O_DSYNC
	if !d.writeback || f.flags&(syncFlags|directFile) != 0 {
		d.lock()
		return d.writeErr
	}
	store.acquire()
	if w := store.pending; w != nil && counter() >= w.deadline {
		store.commitWrites()
	}
	if d.writeErr == 0 {
		if n := p.bufferWrite(f, addr, count, at, vector, advance, atEnd); n != 0 {
			return n
		}
		// A bad address or oversized transfer can abandon a borrowed
		// frame before the first window has been published.
		store.releaseUnusedFrame()
	}
	store.commitWrites()
	return d.writeErr
}

func (p *process) bufferWrite(f *description, addr, count, at uint64, vector, advance, atEnd bool) uint64 {
	d := p.app.disk
	w := store.window(d, f.id)
	if advance {
		at = f.pos
	}
	if atEnd {
		// Serialize O_APPEND and RWF_APPEND across separate opens.
		if w != nil {
			at = max(w.size, w.offset+w.n)
		} else if e, ok := d.Entry(f.id); ok {
			at = e.Size
		} else {
			return 0
		}
	}
	if w != nil && at != w.offset+w.n {
		store.commitWindow(w)
		w = nil
		if d.writeErr != 0 {
			return d.writeErr
		}
	}
	// Do not buffer holes. Leave space for a fresh extent and for
	// outer chunks shared with a clone. Preserve synchronous errors
	// at the size limit or when space is tight.
	var size uint64
	var area []byte
	if w != nil {
		area = w.area
	} else {
		e, ok := d.Entry(f.id)
		if !ok || at > e.Size || d.Volume.ReadOnly() || d.ReadOnly() ||
			d.large.Free() < 2*fs.ChunkSize || store.Free() < 4*fs.ChunkSize {
			return 0
		}
		size = e.Size
		w, area = store.newWindow(d)
		if w == nil {
			return 0
		}
	}
	// No pointer to application memory survives a disk wait. A bad
	// vector can only change bytes beyond the pending prefix.
	limit := min(transferMax, uint64(len(area))-w.n, blockSize-(at&blockMask), d.Sectors()*512-at)
	dst := area[w.n : w.n+limit]
	n := count
	if vector {
		n = p.gatherVector(dst, addr, count)
		if n == 0 {
			return 0
		}
	} else {
		if n > limit {
			return 0
		}
		src := p.user(addr, n, vm.Read)
		if src == nil {
			return 0
		}
		buffer.Copy(dst, src)
	}
	if w.disk == nil {
		w.disk, w.id, w.offset, w.size, w.area = d, f.id, at, size, area
		// Five milliseconds from the first write, even on a busy stream.
		w.deadline = counter() + frequency()/200
		if store.pending == nil || w.deadline < store.pending.deadline {
			store.pending = w
		}
		c := thisCPU()
		c.nextTimer = min(c.nextTimer, w.deadline)
		armTimer(c.nextTimer)
	}
	w.n += n
	w.modified = fileTime()
	end := at + n
	full := w.n == uint64(len(w.area))
	if full && store.writeFrame == 0 && end&blockMask != 0 && end != w.size {
		full = !store.growWindow()
	}
	if full || end&blockMask == 0 {
		store.commitWindow(w)
		if d.writeErr != 0 {
			return d.writeErr
		}
	}
	if advance {
		f.pos = end
	}
	return n
}

// Use existing memory for the first file. If another file needs
// buffering, share a single frame in equal slices. Fall back to a
// synchronous write when the first file already uses too much of it.
func (s *volumeStore) newWindow(d *appDisk) (*writeWindow, []byte) {
	first := &s.windows[0]
	if s.pending == nil {
		// The allocation maps can leave less than one full transfer
		// in the final mount block. Borrow the normal writeback frame
		// on demand. Under pressure, small writes still fit locally.
		if len(d.buffer) < transferMax {
			if area := s.borrowFrame(d); area != nil {
				return first, area
			}
		}
		return first, d.buffer
	}
	const part = blockSize / uint64(len(s.windows))
	if first.n > part || d.large.Free() < 8*fs.ChunkSize || s.Free() < 16*fs.ChunkSize {
		return nil, nil
	}
	for i := range s.windows {
		w := &s.windows[i]
		if w.disk != nil {
			continue
		}
		if s.writeFrame == 0 && !s.growWindow() {
			return nil, nil
		}
		if first.disk != nil {
			first.area = first.area[:part:part]
		}
		return w, physicalMemory(s.writeFrame+uint64(i)*part, part)
	}
	return nil, nil
}

// Only the first slot can occupy the mount buffer. Leave headroom
// for the new draft and for copies of outer chunks shared with clones.
func (s *volumeStore) growWindow() bool {
	w := &s.windows[0]
	area := s.borrowFrame(w.disk)
	if area == nil {
		return false
	}
	buffer.Copy(area, w.area[:w.n])
	w.area = area
	return true
}

func (s *volumeStore) borrowFrame(d *appDisk) []byte {
	if frames.Free() < 96<<20 || d.large.Free() < 4*fs.ChunkSize || s.Free() < 8*fs.ChunkSize {
		return nil
	}
	s.writeFrame = frames.Block()
	if s.writeFrame == 0 {
		return nil
	}
	return physicalMemory(s.writeFrame, blockSize)
}
