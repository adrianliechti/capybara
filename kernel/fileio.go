//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

func (p *process) fileAt(f *description, addr, count, offset uint64, write, advance bool) uint64 {
	if !f.permitsIO(write) {
		return badFD
	}
	if int64(offset) < 0 {
		return invalid
	}
	if p.hostShell() && hostFD(f) {
		return p.hostIO(f, addr, count, offset, write, advance)
	}
	if f.kind == directoryFile {
		return isDir
	}
	if count == 0 {
		return 0
	}
	if f.kind == memoryFile {
		return p.memoryIO(f, addr, count, offset, write, advance)
	}
	if f.kind == regularFile {
		v := p.app.disk
		f.refs++
		var n uint64
		atEnd := f.flags&appendFile != 0
		if write {
			n = p.lockWrite(f, addr, count, offset, false, advance, atEnd)
		} else {
			v.lockRead(f.id)
		}
		if n == 0 {
			n = p.regularTransfer(f, addr, count, offset, write, advance, atEnd)
		}
		v.unlock()
		p.dropFile(f)
		return n
	}
	if write {
		switch f.kind {
		case nullFile, zeroFile, randomFile:
			return count
		}
		return notSeekable
	}
	var data []byte
	switch f.kind {
	case nullFile:
		return 0
	case zeroFile, randomFile:
		count = min(count, fs.MaxSize)
		b := p.user(addr, count, vm.Write)
		if b == nil {
			return badAddress
		}
		if f.kind == zeroFile {
			clear(b)
		} else if !randomBytes(b) {
			return inputOutput
		}
		return count
	case infoFile:
		data = f.data[:f.size]
	case executableFile, bundleFile:
		data = f.program
	default:
		return notSeekable
	}
	if offset >= uint64(len(data)) {
		return 0
	}
	size := min(count, uint64(len(data))-offset, transferMax)
	dst := p.user(addr, size, vm.Write)
	if dst == nil {
		return badAddress
	}
	copy(dst, data[offset:offset+size])
	if advance {
		f.pos += size
	}
	return size
}

// A device transaction is smaller than a user transfer. The caller locks
// the file position across all chunks and vectors. Reacquire user memory
// after each disk operation and report prior progress on a later error.
func (p *process) regularTransfer(f *description, addr, count, offset uint64, write, advance, atEnd bool) uint64 {
	if advance {
		offset = f.pos
	}
	count = min(count, transferMax)
	// A single overwrite can span several device requests. Copy
	// the whole range under the kernel lock and commit it as one
	// draft. Retain short-write behavior on a bad page or full disk.
	d := p.app.disk
	if d.writeErr != 0 {
		return d.writeErr
	}
	if write && !atEnd && d.backing.store != nil && count > fs.MaxSize &&
		count <= uint64(len(d.buffer)) && (offset|count)&pageMask == 0 {
		if e, ok := d.Entry(f.id); ok && offset <= e.Size && count <= e.Size-offset {
			done := p.regularIO(f, addr, count, offset, true, advance, false)
			if done != noSpace && done != badAddress {
				return done
			}
		}
	}
	n := uint64(0)
	for n < count {
		chunk := min(count-n, fs.MaxSize)
		done := p.regularIO(f, addr+n, chunk, offset+n, write, advance, atEnd)
		if int64(done) < 0 {
			if n == 0 {
				return done
			}
			break
		}
		n += done
		if done < chunk {
			break
		}
	}
	return n
}

// Gather without waiting for the disk or changing the file. Only the
// returned prefix is valid. A fault, oversized vector or empty transfer
// leaves the ordinary path to implement partial progress.
func (p *process) gatherVector(dst []byte, addr, n uint64) uint64 {
	if !p.resident(addr, 16*n, false) {
		return 0
	}
	v := p.words(addr, 2*n, vm.Read)
	if v == nil {
		return 0
	}
	var copied uint64
	for i := range n {
		data, size := v[2*i], v[2*i+1]
		if size == 0 {
			continue
		}
		if size > uint64(len(dst))-copied || !p.resident(data, size, false) {
			return 0
		}
		buffer.Copy(dst[copied:], raw(data, size))
		copied += size
	}
	return copied
}

// Even synchronous writes can commit an aligned vector in one draft.
func (p *process) overwriteVector(f *description, addr, n, offset uint64, advance bool) (uint64, bool) {
	d := p.app.disk
	if advance {
		offset = f.pos
	}
	if d.backing.store == nil || offset&pageMask != 0 {
		return 0, false
	}
	e, ok := d.Entry(f.id)
	if !ok || offset >= e.Size {
		return 0, false
	}
	limit := min(uint64(len(d.buffer)), transferMax, e.Size-offset)
	copied := p.gatherVector(d.buffer[:limit], addr, n)
	if copied == 0 || copied&pageMask != 0 {
		return 0, false
	}
	if why := d.writeFileData(f.id, offset, d.buffer[:copied], e.Size, fileTime(), f.flags&directFile != 0); why != fs.OK {
		err := fileError(why)
		return err, err != noSpace
	}
	if advance {
		f.pos = offset + copied
	}
	return copied, true
}

func (p *process) regularIO(f *description, addr, count, offset uint64, write, advance, atEnd bool) uint64 {
	v := p.app.disk
	e, ok := v.Entry(f.id)
	if !ok {
		return badFD
	}
	if write {
		if atEnd {
			offset = e.Size
		}
		if offset > v.Sectors()*512 || count > v.Sectors()*512-offset {
			return ^uint64(26)
		}
		in := p.user(addr, count, vm.Read)
		if in == nil {
			return badAddress
		}
		buffer.Copy(v.buffer, in)
		if why := v.writeFileData(f.id, offset, v.buffer[:count], e.Size, fileTime(), f.flags&directFile != 0); why != fs.OK {
			return fileError(why)
		}
	} else {
		if offset >= e.Size {
			return 0
		}
		count = p.readFileData(f.id, addr, offset, min(count, e.Size-offset), e.Size, f.flags&directFile != 0)
		if int64(count) < 0 {
			return count
		}
	}
	if advance {
		f.pos = offset + count
	}
	return count
}

func (p *process) resize(f *description, size uint64) uint64 {
	if int64(size) < 0 {
		return invalid
	}
	if f.kind == memoryFile {
		return p.resizeMemory(f, size)
	}
	if f.kind != regularFile {
		return invalid
	}
	v := p.app.disk
	if size > v.Sectors()*512 {
		return ^uint64(26)
	}
	return fileError(v.Rewrite(f.id, 0, nil, size, fileTime()))
}

// WFS2 allocates every block up to EOF. Growing a file reserves and
// zeroes the new blocks in the same transaction as the size change.
func (p *process) allocateFile(f *description, mode, offset, length uint64) uint64 {
	if !f.permitsIO(true) {
		return badFD
	}
	if int64(offset) < 0 || int64(length) <= 0 {
		return invalid
	}
	if f.kind != regularFile && f.kind != memoryFile || mode != 0 {
		return noOperation
	}
	if end := offset + length; end > p.statData(f).size {
		return p.resize(f, end)
	}
	return 0
}

func (p *process) descriptorOp(n, fd, a, b uint64) uint64 {
	f := p.file(fd)
	if f == nil || f.flags&pathOnly != 0 && n != 80 && n != 50 {
		return badFD
	}
	switch n {
	case 46: // ftruncate
		if f.flags&3 == 0 {
			return invalid
		}
		return p.resize(f, a)
	case 50: // fchdir
		if f.kind != directoryFile {
			return notDir
		}
		p.chdir(f.id)
		return 0
	case 52: // fchmod
		if f.id == 0 || f.kind != directoryFile && f.kind != regularFile {
			return notPermitted
		}
		return p.attributeOp(f, 53, a)
	case 55: // fchown
		return p.attributeOp(f, 54, uint64(uint32(a))|b<<32)
	case 61:
		return p.getdents(f, a, b)
	case 62: // lseek
		switch f.kind {
		case nullFile, randomFile, zeroFile:
			return 0
		case regularFile, infoFile, directoryFile, executableFile, bundleFile, memoryFile:
		default:
			return notSeekable
		}
		var base uint64
		switch b {
		case 0:
		case 1:
			base = f.pos
		case 2:
			base = p.statData(f).size
		default:
			return invalid
		}
		if int64(base+a) < 0 {
			return invalid
		}
		f.pos = base + a
		return f.pos
	case 80:
		return p.putStat(n, p.statData(f), a)
	case 82, 83: // fsync, fdatasync after taking the mount lock
		if f.kind == directoryFile || f.kind == regularFile || f.kind == memoryFile {
			return 0
		}
		return invalid
	}
	return unsupported
}

const (
	virtualStart = 2 + fs.MaxFiles
	fdStart      = virtualStart + uint64(len(virtualFiles))
)

// Keep directory cookies stable across separate reads. Virtual entries
// have their own slots following the ordinary WFS2 entries.
func (p *process) dirEntry(dir []byte, id int, pos uint64, buf []byte) ([]byte, uint64, byte) {
	v := p.app.disk
	switch {
	case pos == 0:
		return buf[:copy(buf, ".")], uint64(id + 1), 4
	case pos == 1:
		n := len(dir) - 1
		for n > 0 && dir[n] != '/' {
			n--
		}
		parent, _ := v.Directory(dir[:n])
		return buf[:copy(buf, "..")], uint64(parent + 1), 4
	case pos < virtualStart:
		number := int(pos) - 1
		e, ok := v.In(id, number)
		if !ok || v.orphan[number] || string(dir) == procFD {
			break
		}
		if p.standardDir(dir) {
			n := copy(buf, dir)
			buf[n] = '/'
			n++
			n += copy(buf[n:], e.Name)
			var shadow description
			if p.virtual(buf[:n], &shadow) {
				break
			}
		}
		kind := byte(8)
		if e.Directory {
			kind = 4
		} else if v.SymlinkAt(number) {
			kind = 10
		} else if v.SocketAt(number) {
			kind = 12
		}
		return e.Name, uint64(number + 1), kind
	case pos < fdStart:
		i := int(pos) - virtualStart
		path := p.virtualName(i)
		if len(path) <= len(dir)+1 || path[len(dir)] != '/' || string(path[:len(dir)]) != string(dir) {
			break
		}
		name := path[len(dir)+1:]
		for _, ch := range name {
			if ch == '/' {
				return nil, 0, 0
			}
		}
		var f description
		f.id = i
		if p.virtualFile(path, &f) {
			st := p.statData(&f)
			kind := byte(st.mode >> 12)
			if string(path) == "/proc/self/exe" {
				kind = 10
			}
			return name, st.ino, kind
		}
	default:
		number := pos - fdStart
		if p.file(number) != nil {
			return buf[:decimal(buf, number)], fs.MaxFiles + 128 + number, 10
		}
	}
	return nil, 0, 0
}

// Linux dirent64 is a 19-byte header followed by the NUL-terminated name
// and padding to an eight-byte boundary. Its offset is the next cursor.
func (p *process) getdents(f *description, addr, size uint64) uint64 {
	if f.kind != directoryFile {
		return notDir
	}
	if !p.mountFiles() {
		return noMemory
	}
	if p.app.disk.orphan[f.id] {
		return noEntry
	}
	var path, entry [fs.MaxPath]byte
	dir, why := p.app.disk.Path(f.id, path[:])
	if why != fs.OK {
		return fileError(why)
	}
	end := fdStart
	if string(dir) == procFD {
		end += uint64(p.top)
	}
	done := uint64(0)
	for f.pos < end {
		name, ino, kind := p.dirEntry(dir, f.id, f.pos, entry[:])
		if name == nil {
			f.pos++
			continue
		}
		n := uint64(19+len(name)+1+7) &^ 7
		if n > size-done {
			if done == 0 {
				return invalid
			}
			break
		}
		b := p.user(addr+done, n, vm.Write)
		if b == nil {
			if done == 0 {
				return badAddress
			}
			break
		}
		clear(b)
		*(*uint64)(unsafe.Pointer(&b[0])) = ino
		*(*uint64)(unsafe.Pointer(&b[8])) = f.pos + 1
		b[16], b[18] = byte(n), kind
		copy(b[19:], name)
		done += n
		f.pos++
	}
	return done
}

func (f *description) diskEntry() bool {
	return f.id != 0 && (f.kind == regularFile || f.kind == directoryFile || f.kind == linkFile || f.kind == socketNode)
}

// The caller holds the disk lock. A removed working directory is kept
// until every descriptor and every process that referred to it has gone.
func (p *process) chdir(id int) {
	previous := p.cwd
	p.cwd = id
	if d := p.app.disk; previous != 0 && d.orphan[previous] && !p.inUse(previous) {
		d.discard(previous)
	}
}

func (p *process) inUse(id int) bool {
	for i := range p.app.fileEnd {
		f := p.app.description(i)
		if f.refs != 0 && (f.id == id && f.diskEntry() || f.unix != nil && f.unix.node == id) {
			return true
		}
	}
	for _, q := range processes {
		if q != nil && q.app == p.app && q.cwd == id {
			return true
		}
	}
	return false
}

// A displaced file that is still open keeps its slot until the final
// close. The temporary name is never listed or opened by an application.
func (d *appDisk) park(path []byte, id int, buf []byte, unlink bool) ([]byte, uint64) {
	n := copy(buf, "/.open-")
	for attempt := range 32 {
		for i := range 6 {
			buf[n+i] = "0123456789abcdef"[(id*32+attempt)>>(i*4)&15]
		}
		hidden := buf[:n+6]
		var err fs.Result
		if unlink {
			err = d.Volume.UnlinkOpen(path, hidden)
		} else {
			err = d.Volume.Rename(path, hidden)
		}
		if err == fs.Exists {
			continue
		}
		if err != fs.OK {
			return nil, fileError(err)
		}
		d.orphan[id] = true
		return hidden, 0
	}
	return nil, busy
}

func (d *appDisk) discard(id int) {
	var buf [fs.MaxPath]byte
	if path, err := d.Path(id, buf[:]); err == fs.OK && d.Volume.Remove(path) == fs.OK {
		d.orphan[id] = false
	}
}

func (p *process) removePath(path []byte, f *description) uint64 {
	v := p.app.disk
	if !p.inUse(f.id) {
		return fileError(v.Volume.Remove(path))
	}
	var buf [fs.MaxName + 1]byte
	_, why := v.park(path, f.id, buf[:], true)
	if why == 0 && !p.inUse(f.id) {
		// The last reference may have closed during disk I/O.
		v.discard(f.id)
	}
	return why
}

func (p *process) renamePath(from, to []byte, f *description, exclusive bool) uint64 {
	v := p.app.disk
	var dest description
	why := p.fileAtPath(to, &dest)
	if why == noEntry {
		return fileError(v.Volume.Rename(from, to))
	}
	if why != 0 {
		return why
	}
	if exclusive {
		return exists
	}
	if !dest.diskEntry() {
		return readOnlyFS
	}
	if dest.id == f.id {
		return 0
	}
	if (dest.kind == directoryFile) != (f.kind == directoryFile) {
		if dest.kind == directoryFile {
			return isDir
		}
		return notDir
	}
	if dest.kind == directoryFile {
		if _, some := v.Next(dest.id, nil); some {
			return notEmpty
		}
	}
	var buf [fs.MaxName + 1]byte
	hidden, why := v.park(to, dest.id, buf[:], false)
	if why != 0 {
		return why
	}
	if err := v.Volume.Rename(from, to); err != fs.OK {
		if v.Volume.Rename(hidden, to) == fs.OK {
			v.orphan[dest.id] = false
		}
		return fileError(err)
	}
	if !p.inUse(dest.id) {
		v.discard(dest.id)
	}
	return 0
}
