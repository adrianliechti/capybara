//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The Linux transfer calls share position handling and may move less than
// requested. Pin both descriptions until the call completes or is interrupted.
func (p *process) transferFile(t *thread, call uint64) uint64 {
	x := &t.x
	in, inOffset, out, outOffset, count := x[0], x[1], x[2], x[3], x[4]
	// Both splice and copy_file_range take unsigned int flags. libc may
	// leave the high half of the syscall register unspecified.
	flags := uint32(x[5])
	nowait := false
	switch call {
	case 71: // sendfile
		out, in, inOffset, count, outOffset = x[0], x[1], x[2], x[3], 0
	case 76: // splice
		if flags&^15 != 0 {
			return invalid
		}
		nowait = flags&2 != 0 // SPLICE_F_NONBLOCK
	case 285: // copy_file_range
		if flags != 0 {
			return invalid
		}
	}
	src, dst := p.file(uint64(uint32(in))), p.file(uint64(uint32(out)))
	if t.status == descriptorWait {
		src, dst = t.source, t.blocked
	}
	if src == nil || dst == nil || src.flags&pathOnly != 0 || dst.flags&pathOnly != 0 ||
		src.flags&3 == 1 || dst.flags&3 == 0 {
		return badFD
	}
	if src.kind == directoryFile || dst.kind == directoryFile {
		return isDir
	}
	if call == 285 {
		if dst.flags&appendFile != 0 {
			return badFD
		}
		if src.kind != regularFile || dst.kind != regularFile {
			return invalid
		}
	} else {
		if call == 76 && src.pipe == dst.pipe { // neither a pipe, or the same pipe
			return invalid
		}
		if dst.kind == regularFile && dst.flags&appendFile != 0 {
			return invalid
		}
		if inOffset != 0 && (src.pipe != nil || src.kind == socketFile) ||
			outOffset != 0 && (dst.pipe != nil || dst.kind == socketFile) {
			return notSeekable
		}
		switch src.kind {
		case regularFile, executableFile, bundleFile:
		case pipeFile, socketFile:
			if call != 76 || src.kind == socketFile && !p.network.Stream(src.id) {
				return invalid
			}
		default:
			return invalid
		}
		switch dst.kind {
		case regularFile, pipeFile, nullFile, zeroFile:
		case socketFile:
			if !p.network.Stream(dst.id) {
				return invalid
			}
		default:
			return invalid
		}
	}
	if count == 0 {
		return 0
	}
	src.refs++
	dst.refs++
	disk := src.kind == regularFile || dst.kind == regularFile
	var n uint64
	if disk {
		p.app.disk.lock()
		n = p.app.disk.writeErr
	}
	if n == 0 {
		n = p.transferChunk(src, dst, inOffset, outOffset, count, call == 285)
	}
	if disk {
		p.app.disk.unlock()
	}
	if n == again && !nowait && (src.flags|dst.flags)&nonblock == 0 && t.status == runnable {
		t.source = src
		p.parkIO(t, dst, call)
	} else {
		p.dropFile(src)
		p.dropFile(dst)
	}
	return n
}

func (p *process) transferOffset(f *description, addr uint64) (uint64, uint64) {
	if addr == 0 {
		return f.pos, 0
	}
	ptr := p.words(addr, 1, vm.Write)
	if ptr == nil {
		return 0, badAddress
	}
	offset := ptr[0]
	if int64(offset) < 0 {
		return 0, invalid
	}
	return offset, 0
}

func (p *process) transferred(f *description, addr, value uint64) bool {
	if addr == 0 {
		f.pos = value
		return true
	}
	// The other threads may have changed the mappings during disk I/O.
	ptr := p.words(addr, 1, vm.Write)
	if ptr == nil {
		return false
	}
	ptr[0] = value
	return true
}

// A pipe can wrap. Offer only the contiguous part, and commit its new head
// or tail after the other end has accepted the bytes. The private volume
// lock serializes file positions. A pipe page used by a disk request also
// stays reserved while the device driver drops the kernel lock.
func (p *process) transferChunk(src, dst *description, inOffset, outOffset, count uint64, checkOverlap bool) uint64 {
	from, err := p.transferOffset(src, inOffset)
	if err != 0 {
		return err
	}
	to, err := p.transferOffset(dst, outOffset)
	if err != 0 {
		return err
	}
	if checkOverlap && (from+count < from || to+count < to) {
		return ^uint64(74) // EOVERFLOW
	}
	if dst.pipe != nil && dst.pipe.reader == nil {
		return brokenPipe
	}
	if q := src.pipe; q != nil {
		if q.busy {
			return again
		}
		if q.used == 0 {
			if q.writer == nil {
				return 0
			}
			return again
		}
	}
	var space []byte
	if q := dst.pipe; q != nil {
		if q.busy || q.used == pageSize {
			return again
		}
		tail := (q.head + q.used) % pageSize
		count = min(count, uint64(pageSize-tail), uint64(pageSize-q.used))
		space = physicalMemory(q.page+uint64(tail), count)
	}
	if src.kind == socketFile { // the destination is always a pipe
		n, errno := p.receiveSocket(src, space, &socketAddress{}, false, false)
		p.settle(src)
		if errno != 0 {
			return -uint64(errno)
		}
		dst.pipe.used += n
		p.pipeChanged(dst)
		p.receiveControl(src.unix, n, 0, nil, nil)
		return uint64(n)
	}

	var data []byte
	d := p.app.disk
	switch src.kind {
	case pipeFile:
		q := src.pipe
		count = min(count, uint64(q.used), uint64(pageSize-q.head))
		data = physicalMemory(q.page+uint64(q.head), count)
	case regularFile:
		e, ok := d.Entry(src.id)
		if !ok {
			return badFD
		}
		if from >= e.Size {
			return 0
		}
		count = min(count, e.Size-from)
		if checkOverlap && src.id == dst.id && max(from, to)-min(from, to) < count {
			return invalid
		}
		buf := d.buffer[:min(count, fs.MaxSize)]
		if dst.pipe != nil {
			dst.pipe.busy = true
			buf = space
		}
		n, why := d.ReadBytes(src.id, from, buf)
		if dst.pipe != nil {
			dst.pipe.busy = false
			if dst.pipe.reader == nil {
				return brokenPipe
			}
		}
		if why != fs.OK {
			return fileError(why)
		}
		data = buf[:n]
	default: // immutable executable or certificate bundle
		if from >= uint64(len(src.program)) {
			return 0
		}
		data = src.program[from : from+min(count, uint64(len(src.program))-from, transferMax)]
	}

	n := uint64(len(data))
	switch dst.kind {
	case socketFile:
		sent, errno := p.sendSocket(dst, data, &socketAddress{}, nil)
		p.settle(dst)
		if errno != 0 {
			return -uint64(errno)
		}
		n = uint64(sent)
	case pipeFile:
		if src.kind != regularFile {
			copy(space, data)
		}
		dst.pipe.used += int(n)
		p.pipeChanged(dst)
	case regularFile:
		e, ok := d.Entry(dst.id)
		if !ok {
			return badFD
		}
		if to+n > d.Sectors()*512 {
			return ^uint64(26) // EFBIG
		}
		if src.pipe != nil {
			src.pipe.busy = true
		}
		why := d.Rewrite(dst.id, to, data, max(e.Size, to+n), fileTime())
		if src.pipe != nil {
			src.pipe.busy = false
		}
		if why != fs.OK {
			return fileError(why)
		}
	}
	if q := src.pipe; q != nil {
		q.head = (q.head + int(n)) % pageSize
		q.used -= int(n)
		p.pipeChanged(src)
	} else if !p.transferred(src, inOffset, from+n) {
		return badAddress
	}
	if dst.kind == regularFile && !p.transferred(dst, outOffset, to+n) {
		return badAddress
	}
	return n
}
