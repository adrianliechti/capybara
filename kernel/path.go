//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	atCWD         = ^uint64(99)
	loop          = ^uint64(39) // ELOOP
	pathOnly      = 0x200000
	accessDenied  = ^uint64(12)
	exists        = ^uint64(16)
	notDir        = ^uint64(19)
	isDir         = ^uint64(20)
	notSeekable   = ^uint64(28)
	longName      = ^uint64(35)
	notEmpty      = ^uint64(38)
	createFile    = 0x40
	exclusiveFile = 0x80
	truncateFile  = 0x200
)

// Share the errno switch across file operations. Inlining it at every
// call site costs over 12 KiB in the ARM64 kernel.
//
//go:noinline
func fileError(err fs.Result) uint64 {
	switch err {
	case fs.Unsupported:
		return noOperation
	case fs.NotFound:
		return noEntry
	case fs.BadName:
		return invalid
	case fs.Exists:
		return exists
	case fs.TooLarge:
		return ^uint64(26)
	case fs.IsDirectory:
		return isDir
	case fs.NotDirectory:
		return notDir
	case fs.NotEmpty:
		return notEmpty
	case fs.TooDeep:
		return longName
	case fs.Busy:
		return busy
	}
	return storeError(err)
}

func fileTime() uint64 { return system.nanoseconds(counter()) + system.wall }

// Copy once. Another thread can change the user bytes during a system call.
// Stop at each page boundary, including for a NUL at the end of a mapping.
func (p *process) userString(addr uint64, dst []byte) (int, uint64) {
	for pos := 0; pos < len(dst); {
		n := min(len(dst)-pos, pageSize-int(addr&pageMask))
		b := p.user(addr, uint64(n), vm.Read)
		if b == nil {
			return 0, badAddress
		}
		for _, ch := range b {
			if ch == 0 {
				return pos, 0
			}
			dst[pos] = ch
			pos++
		}
		addr += uint64(n)
	}
	return 0, longName
}

func (p *process) directory(fd uint64) (int, uint64) {
	if int32(fd) == -100 {
		return p.cwd, 0
	}
	f := p.file(fd)
	if f == nil {
		return 0, badFD
	}
	if f.kind != directoryFile {
		return 0, notDir
	}
	return f.id, 0
}

func (p *process) standardDir(path []byte) bool {
	for _, dir := range p.appDirs() {
		if string(path) == dir {
			return true
		}
	}
	return false
}

// Walk each component before applying "..". A missing directory or a
// non-directory cannot disappear through lexical path normalization.
// Expand relative symlinks from their containing directory, and absolute
// ones from this application's root. Neither can name a raw volume.
func (p *process) pathAt(dir, path uint64, out []byte, follow, mkdir bool) ([]byte, uint64) {
	var raw [fs.MaxPath + 1]byte
	n, err := p.userString(path, raw[:])
	if err != 0 {
		return nil, err
	}
	return p.walkPath(dir, raw[:], n, out, follow, mkdir)
}

// A socket pathname has an explicit length and can lack a trailing NUL.
// Both forms of input need MaxPath bytes of scratch space for symlinks.
func (p *process) walkPath(dir uint64, raw []byte, n int, out []byte, follow, mkdir bool) ([]byte, uint64) {
	if n == 0 {
		return nil, noEntry
	}
	b := raw[:n]
	out[0] = '/'
	end := 1
	if b[0] != '/' {
		id, e := p.directory(dir)
		if e != 0 {
			return nil, e
		}
		if id != 0 {
			if p.app.disk.orphan[id] {
				return nil, noEntry
			}
			s, why := p.app.disk.Path(id, out)
			if why != fs.OK {
				return nil, fileError(why)
			}
			end = copy(out, s)
		}
	}
	links := 0
	for len(b) > 0 {
		if b[0] == '/' {
			b = b[1:]
			continue
		}
		i := 0
		for i < len(b) && b[i] != '/' {
			i++
		}
		part := b[:i]
		b = b[i:]
		switch string(part) {
		case ".":
			continue
		case "..":
			for end > 1 && out[end-1] != '/' {
				end--
			}
			end = max(end-1, 1)
			continue
		}
		base := end
		if end > 1 {
			if end == len(out) {
				return nil, longName
			}
			out[end] = '/'
			end++
		}
		if len(part) > fs.UnixMaxName || end+len(part) > len(out) {
			return nil, longName
		}
		end += copy(out[end:], part)
		if p.app.disk == nil && string(out[:end]) == "/dev/fd" && !p.mountFiles() {
			return nil, noMemory
		}
		if len(b) == 0 && !follow {
			break
		}
		// A fresh volatile disk is mounted on its first write. These
		// directories already exist for the virtual files it overlays.
		if p.app.disk == nil && p.standardDir(out[:end]) || len(b) != 0 && deviceDir(out[:end]) {
			continue
		}
		if underFD(out[:end]) {
			var target [fs.MaxPath]byte
			fd, link := p.fdTarget(out[:end], target[:])
			if fd == nil {
				return nil, noEntry
			}
			if len(b) == 0 {
				break
			}
			if fd.kind != directoryFile {
				return nil, notDir
			}
			if link[0] != '/' {
				return nil, noEntry
			}
			end = copy(out, link)
			continue
		}
		var f description
		err := p.fileAtPath(out[:end], &f)
		if err != 0 {
			if err == noEntry {
				if mkdir {
					for len(b) > 0 && b[0] == '/' {
						b = b[1:]
					}
				}
				if len(b) == 0 {
					break
				}
			}
			return nil, err
		}
		if f.kind == linkFile {
			links++
			if links > 40 {
				return nil, loop
			}
			var target [fs.MaxPath]byte
			n, why := p.app.disk.ReadBytes(f.id, 0, target[:])
			if why != fs.OK {
				return nil, fileError(why)
			}
			if n == 0 {
				return nil, noEntry
			}
			if n+len(b) > fs.MaxPath {
				return nil, longName
			}
			copy(raw[n:], b)
			copy(raw[:], target[:n])
			b = raw[:n+len(b)]
			end = base
			if b[0] == '/' {
				end = 1
			}
			continue
		}
		if len(b) != 0 && f.kind != directoryFile {
			return nil, notDir
		}
	}
	return out[:end], 0
}

func (p *process) fileAtPath(path []byte, f *description) uint64 {
	if p.virtual(path, f) {
		return 0
	}
	if string(path) == "/" {
		f.kind = directoryFile
		return 0
	}
	if p.app.disk == nil {
		return noEntry
	}
	e, err := p.app.disk.Stat(path)
	if err != fs.OK {
		return fileError(err)
	}
	if p.app.disk.orphan[e.Number] {
		return noEntry
	}
	f.kind, f.id = regularFile, e.Number
	if e.Directory {
		f.kind = directoryFile
	} else if p.app.disk.SymlinkAt(e.Number) {
		f.kind = linkFile
	} else if p.app.disk.SocketAt(e.Number) {
		f.kind = socketNode
	}
	return 0
}

func (p *process) openAt(path []byte, flags, mode uint64) uint64 {
	if flags&pathOnly != 0 {
		flags &= pathOnly | directoryOnly | noFollow | closeOnExec
	}
	if flags&3 == 3 {
		return invalid
	}
	if p.freeFD(0) == tooManyFiles {
		return tooManyFiles
	}
	if flags&(createFile|truncateFile) != 0 {
		if _, err := p.freeFile(); err != 0 {
			return err
		}
	}
	var value description
	err := p.fileAtPath(path, &value)
	if err == noEntry && (flags&createFile != 0 || p.standardDir(path)) {
		if !p.mountFiles() {
			return noMemory
		}
		err = p.fileAtPath(path, &value)
	}
	if err == 0 && flags&(createFile|exclusiveFile) == createFile|exclusiveFile {
		return exists
	}
	if err == noEntry && flags&createFile != 0 {
		if flags&directoryOnly != 0 {
			return invalid
		}
		d := p.app.disk
		if why := d.CreateFile(path, p.maskMode(mode), fileTime(), true); why != fs.OK {
			return fileError(why)
		}
		if why := d.Commit(); why != fs.OK {
			return fileError(why)
		}
		if err = p.fileAtPath(path, &value); err != 0 {
			return err
		}
		flags &^= truncateFile
	} else if err != 0 {
		return err
	}
	if flags&pathOnly == 0 && (value.kind == linkFile || flags&noFollow != 0 && string(path) == "/proc/self/exe") {
		return loop
	}
	if flags&directoryOnly != 0 && value.kind != directoryFile {
		return notDir
	}
	if value.kind == socketNode && flags&pathOnly == 0 {
		return ^uint64(5) // ENXIO
	}
	if flags&(3|truncateFile) != 0 {
		switch value.kind {
		case directoryFile:
			return isDir
		case infoFile, executableFile, bundleFile:
			return readOnlyFS
		case regularFile:
			if flags&truncateFile != 0 {
				if e := p.app.disk.Rewrite(value.id, 0, nil, 0, fileTime()); e != fs.OK {
					return fileError(e)
				}
			}
		}
	}
	if (value.kind == ptyMaster || value.kind == ptySlave) && flags&pathOnly == 0 {
		return p.openPTY(value.id, flags)
	}
	if value.kind == cardFile && flags&pathOnly == 0 {
		return p.openCard(value.id == cardRender, flags)
	}
	fd := p.newFile(value.kind, flags&^(createFile|exclusiveFile|truncateFile), value.id)
	if f := p.file(fd); f != nil {
		f.data, f.size = value.data, value.size
		f.program, f.image = value.program, value.image
		if f.image != nil {
			f.image.users++
		}
		if f.kind == eventsFile {
			f.pos = inputs[f.id].Now()
		}
	}
	return fd
}

func (p *process) fileOp(n, a, b, c, d, e uint64) uint64 {
	if p.hostShell() {
		if res := p.hostOp(n, a, b, c, d, e); res != hostPass {
			return res
		}
	}
	if n == 56 {
		if fd := p.openVolume(b, c); fd != noEntry {
			return fd
		}
	}
	if n == 80 {
		if f := p.volume(a); f != nil {
			st := fileStat{ino: f.Size(), mode: 0100444, size: f.Size()}
			// A launcher must distinguish a new volume from one that merely
			// has zeros in its first block before creating a filesystem.
			if s := f.store; s != nil {
				s.Lock()
				_, _, _, st.allocated = s.Volume(f.index - 1)
				s.Unlock()
				st.sparse = true
			}
			return p.putStat(n, st, b)
		}
	}
	if v := p.app.disk; v != nil {
		if (n == 82 || n == 83) && v.writeback {
			if f := p.file(a); f != nil && f.kind == regularFile && f.flags&pathOnly == 0 {
				f.refs++
				result := v.syncFile(f.id)
				p.dropFile(f)
				return result
			}
		}
		v.lock()
		result := v.writeErr
		if result == 0 {
			result = p.diskOp(n, a, b, c, d, e)
		}
		v.unlock()
		return result
	}
	return p.diskOp(n, a, b, c, d, e)
}

func (p *process) diskOp(n, a, b, c, d, e uint64) uint64 {
	var buf [fs.MaxPath]byte
	// The original faccessat and fchmodat syscalls have no flag
	// argument. Only the newer variants interpret the fourth register.
	switch n {
	case 439: // faccessat2
		if d&^(0x100|0x200|0x1000) != 0 || c&^7 != 0 {
			return invalid
		}
	case 452: // fchmodat2
		if d&^(0x100|0x1000) != 0 {
			return invalid
		}
	case 79: // newfstatat
		if d&^(0x100|0x800|0x1000) != 0 {
			return invalid
		}
	case 291: // statx(dirfd, name, flags, mask, buffer)
		if c&^(0x100|0x800|0x1000|0x6000) != 0 || c&0x6000 == 0x6000 || d&0x80000000 != 0 {
			return invalid
		}
		c, d = e, c // same path and buffer handling as newfstatat
	case 54: // fchownat
		if e&^(0x100|0x1000) != 0 {
			return invalid
		}
		c, d = uint64(uint32(c))|d<<32, e
	case 88: // utimensat
		if d&^(0x100|0x1000) != 0 || b == 0 && d != 0 {
			return invalid
		}
	}
	switch n {
	case 43, 44: // statfs, fstatfs
		if n == 43 {
			path, err := p.pathAt(atCWD, a, buf[:], true, false)
			if err != 0 {
				return err
			}
			if !p.standardDir(path) {
				var f description
				if err := p.fileAtPath(path, &f); err != 0 {
					return err
				}
			}
		} else if p.file(a) == nil {
			return badFD
		}
		if !p.mountFiles() {
			return noMemory
		}
		out := p.words(b, 15, vm.Write)
		if out == nil {
			return badAddress
		}
		v := p.app.disk
		clear(out)
		out[0], out[1] = 0x32534657, fs.BlockSize // WFS2
		out[2], out[3] = v.Sectors()*512/fs.BlockSize, v.FreeBytes()/fs.BlockSize
		out[4], out[5], out[6] = out[3], fs.MaxFiles, uint64(v.FreeSlots())
		out[7], out[8], out[9] = uint64(p.app.scope), fs.UnixMaxName, fs.BlockSize
		return 0
	case 17: // getcwd
		path := buf[:1]
		path[0] = '/'
		if p.cwd != 0 {
			if p.app.disk.orphan[p.cwd] {
				return noEntry
			}
			var why fs.Result
			path, why = p.app.disk.Path(p.cwd, buf[:])
			if why != fs.OK {
				return fileError(why)
			}
		}
		size := uint64(len(path) + 1)
		if b < size {
			return ^uint64(33)
		} // ERANGE
		out := p.user(a, size, vm.Write)
		if out == nil {
			return badAddress
		}
		copy(out, path)
		out[len(path)] = 0
		return size
	case 46, 50, 52, 55, 61, 62, 80, 82, 83:
		return p.descriptorOp(n, a, b, c)
	case 47:
		return p.allocateFile(p.file(a), b, c, d)
	case 36: // symlinkat uses target, dirfd, linkpath
		a, b, c = b, c, a
	case 88:
		if b == 0 {
			if f := p.file(a); f != nil {
				return p.utimens(f, c)
			}
			return badFD
		}
	case 45, 49: // truncate, chdir use a single path
		a, b, c = atCWD, a, b
	}
	if d&0x1000 != 0 && (n == 54 || n == 79 || n == 88 || n == 291 || n == 439 || n == 452) { // AT_EMPTY_PATH
		if first := p.user(b, 1, vm.Read); first != nil && first[0] == 0 || b == 0 && (n == 79 || n == 291) {
			f := p.file(a)
			if int32(a) == -100 {
				f = &description{kind: directoryFile, id: p.cwd}
			}
			if f == nil {
				return badFD
			}
			return p.attributeOp(f, n, c)
		}
	}
	follow := true
	switch n {
	case 34, 35, 36, 38, 78, 276:
		follow = false
	case 56:
		follow = c&noFollow == 0 && c&(createFile|exclusiveFile) != createFile|exclusiveFile
	case 54, 79, 88, 291, 439, 452:
		follow = d&0x100 == 0
	}
	path, err := p.pathAt(a, b, buf[:], follow, n == 34)
	if err != 0 {
		return err
	}
	if underFD(path) {
		var storage [fs.MaxPath]byte
		fd, target := p.fdTarget(path, storage[:])
		if fd == nil {
			return noEntry
		}
		switch n {
		case 78:
			return p.putLink(target, c, d)
		case 79, 291:
			if follow {
				return p.putStat(n, p.statData(fd), c)
			}
			number := parseNumber(path[len(procFD)+1:], volumeBase-1)
			return p.putStat(n, fileStat{ino: fs.MaxFiles + 128 + number, mode: 0120700, size: uint64(len(target))}, c)
		case 56, 49, 48, 439:
			if !follow {
				return loop
			}
			// Only real filesystem objects can be reopened by path.
			if target[0] != '/' {
				return noOperation
			}
			path = target
		default:
			return readOnlyFS
		}
	}
	if n == 56 {
		return p.openAt(path, c, d)
	}
	if n == 78 && string(path) == "/proc/self/exe" { // readlinkat
		return p.putLink(p.programPath[:p.programLen], c, d)
	}
	var f description
	if p.app.disk == nil && (n == 34 || n == 36 || n == 49 || p.standardDir(path)) {
		if !p.mountFiles() {
			return noMemory
		}
	}
	err = p.fileAtPath(path, &f)
	v := p.app.disk
	if n == 36 {
		if err == 0 {
			return exists
		}
		if err != noEntry {
			return err
		}
		var target [fs.MaxPath + 1]byte
		size, why := p.userString(c, target[:])
		if why != 0 {
			return why
		}
		if size == 0 {
			return noEntry
		}
		return fileError(v.Symlink(path, target[:size], fileTime()))
	}
	if n == 34 { // mkdirat
		if err == 0 {
			return exists
		}
		return fileError(v.CreateDirectory(path, p.maskMode(c), fileTime()))
	}
	if err != 0 {
		return err
	}
	switch n {
	case 79, 291: // newfstatat, statx
		st := p.statData(&f)
		if d&0x100 != 0 && string(path) == "/proc/self/exe" {
			st.mode, st.size = 0120777, uint64(p.programLen)
		}
		return p.putStat(n, st, c)
	case 78:
		if f.kind != linkFile || d == 0 {
			return invalid
		}
		var target [fs.MaxPath]byte
		n, why := v.ReadBytes(f.id, 0, target[:])
		if why != fs.OK {
			return fileError(why)
		}
		return p.putLink(target[:n], c, d)
	case 88:
		return p.utimens(&f, c)
	case 48, 439, 53, 54, 452:
		return p.attributeOp(&f, n, c)
	case 49:
		if f.kind != directoryFile {
			return notDir
		}
		p.chdir(f.id)
		return 0
	}
	if !f.diskEntry() {
		return readOnlyFS
	}
	switch n {
	case 35: // unlinkat
		if p.standardDir(path) {
			return busy
		}
		if c&^0x200 != 0 {
			return invalid
		}
		if f.kind == directoryFile && c == 0 {
			return isDir
		}
		if f.kind != directoryFile && c != 0 {
			return notDir
		}
		return p.removePath(path, &f)
	case 38, 276: // renameat, renameat2
		if n == 276 && e&^1 != 0 {
			return invalid
		}
		var dest [fs.MaxPath]byte
		to, why := p.pathAt(c, d, dest[:], false, false)
		if why != 0 {
			return why
		}
		if p.standardDir(path) || p.standardDir(to) || underFD(to) {
			return busy
		}
		return p.renamePath(path, to, &f, n == 276 && e == 1)
	case 45:
		return p.resize(&f, c)
	}
	return unsupported
}

func (p *process) attributeOp(f *description, n, arg uint64) uint64 {
	switch n {
	case 79, 291:
		return p.putStat(n, p.statData(f), arg)
	case 88:
		return p.utimens(f, arg)
	case 48, 439: // faccessat, faccessat2
		if arg&^7 != 0 {
			return invalid
		}
		if arg&1 != 0 && f.kind != directoryFile && p.statData(f).mode&0111 == 0 {
			return accessDenied
		}
		if arg&2 != 0 && (f.kind == infoFile || f.kind == executableFile || f.kind == bundleFile) {
			return accessDenied
		}
		return 0
	case 53, 54, 452:
		if f.kind == linkFile && n != 54 {
			return noOperation
		}
		if !f.diskEntry() {
			return readOnlyFS
		}
		v := p.app.disk
		if n == 54 {
			// The only owner and group are root. Each -1 keeps the
			// existing value. A successful chown still changes ctime.
			uid, gid := uint32(arg), uint32(arg>>32)
			if uid != 0 && uid != ^uint32(0) || gid != 0 && gid != ^uint32(0) {
				return notPermitted
			}
			arg, _ = v.Attributes(f.id)
		}
		accessed, modified, _ := v.Times(f.id)
		return fileError(v.SetMetadata(f.id, arg, accessed, modified, fileTime()))
	}
	return unsupported
}

func (p *process) putLink(target []byte, addr, size uint64) uint64 {
	if size == 0 {
		return invalid
	}
	out := p.user(addr, min(size, uint64(len(target))), vm.Write)
	if out == nil {
		return badAddress
	}
	return uint64(copy(out, target))
}

// Explicit timestamps are independent. Reads use noatime semantics so
// reporting file contents never requires a disk write.
func (p *process) utimens(f *description, times uint64) uint64 {
	if !f.diskEntry() {
		return readOnlyFS
	}
	v := p.app.disk
	now := fileTime()
	values := [2]uint64{now, now}
	if times != 0 {
		ts := p.words(times, 4, vm.Read)
		if ts == nil {
			return badAddress
		}
		const nowFlag = 1<<30 - 1
		const omitFlag = nowFlag - 1
		if ts[1] == omitFlag && ts[3] == omitFlag {
			return 0
		}
		atime, mtime, _ := v.Times(f.id)
		for i, old := range [2]uint64{atime, mtime} {
			sec, nsec := int64(ts[2*i]), ts[2*i+1]
			switch nsec {
			case omitFlag:
				values[i] = old
			case nowFlag:
			default:
				if nsec >= 1e9 {
					return invalid
				}
				if sec < -9223372037 || sec == -9223372037 && nsec < 145224192 ||
					sec > 9223372036 || sec == 9223372036 && nsec > 854775807 {
					return ^uint64(74) // EOVERFLOW
				}
				values[i] = uint64(sec)*1e9 + nsec
			}
		}
	}
	mode, _ := v.Attributes(f.id)
	return fileError(v.SetMetadata(f.id, mode, values[0], values[1], now))
}
