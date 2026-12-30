package nfs

import (
	"encoding/binary"
	"strings"
	"unicode/utf8"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

func (d *decoder) component() (string, uint32) {
	name := string(d.opaque(maxRecord))
	switch {
	case d.bad:
		return "", badXDR
	case len(name) > fs.HostName:
		return "", nameTooLong
	case name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || !utf8.ValidString(name):
		return "", badName
	}
	return name, ok
}

func (c *compound) selectFile(id uint32) {
	c.current, c.state = id, stateID{}
}

func (s *compound) stat(id uint32) (files.Entry, uint32) {
	f, err := s.store.OnMount(id).Stat("")
	st := status(err)
	if st == noEnt || st == ok && f.Instance != id {
		st = stale
	}
	return f, st
}

func (c *compound) fileOp(op uint32) uint32 {
	switch op {
	case opPutRootFH, opPutPubFH:
		f, err := c.store.OnMount(fs.ShareRoot).Stat("")
		if err != nil {
			return status(err)
		}
		c.selectFile(f.Instance)
		return ok
	case opPutFH:
		h := c.d.opaque(128)
		if len(h) != 12 {
			return badHandle
		}
		if binary.BigEndian.Uint64(h) != c.epoch {
			return stale
		}
		id := binary.BigEndian.Uint32(h[8:])
		if id == 0 {
			return badHandle
		}
		c.selectFile(id)
		_, st := c.stat(id)
		return st
	case opRestoreFH:
		if c.saved == 0 {
			return restoreFH
		}
		c.current, c.state = c.saved, c.savedState
		return ok
	}
	if c.current == 0 {
		return noFileHandle
	}
	store := c.store.OnMount(c.current)
	switch op {
	case opGetFH:
		c.out.opaque(c.handle(c.current))
	case opSaveFH:
		c.saved, c.savedState = c.current, c.state
	case opLookup, opLookupP, opSecInfo, opSecInfoNoName:
		name := ".."
		if op == opLookup || op == opSecInfo {
			var st uint32
			name, st = c.d.component()
			if st != ok {
				return st
			}
		}
		if op == opSecInfoNoName {
			switch c.d.uint() {
			case 0:
				name = ""
			case 1:
			default:
				return invalid
			}
		}
		if name == ".." && c.current == fs.ShareRoot {
			return noEnt
		}
		f, err := store.Stat(name)
		if err != nil {
			return status(err)
		}
		if op == opSecInfo || op == opSecInfoNoName {
			c.out.uint(1)
			c.out.uint(authSys)
			c.selectFile(0)
		} else {
			c.selectFile(f.Instance)
		}
	case opAccess, opGetAttr, opVerify, opNVerify:
		f, st := c.stat(c.current)
		if st != ok {
			return st
		}
		switch op {
		case opGetAttr:
			mask, _ := c.d.bitmap()
			return c.attributes(&c.out, f, mask)
		case opAccess:
			requested := c.d.uint() & 63
			allowed := requested
			if f.ReadOnly {
				allowed &^= 4 | 8 | 16
			}
			if !f.IsDir() && f.Mode()&0111 == 0 {
				allowed &^= 32
			}
			c.out.uint(requested)
			c.out.uint(allowed)
		default:
			return c.verify(f, op == opNVerify)
		}
	case opReadDir:
		return c.readDir(store)
	case opReadLink:
		return invalid
	case opOpen:
		return c.open(store)
	case opClose, opOpenDowngrade:
		return c.closeOrDowngrade(op)
	case opLock, opLockT, opLockU:
		return c.lock(op)
	case opRead, opReadPlus, opSeek, opIOAdvise, opWrite:
		return c.io(store, op)
	case opCommit:
		c.d.hyper()
		c.d.uint()
		if f, st := c.stat(c.current); st != ok {
			return st
		} else if f.IsDir() {
			return isDir
		}
		c.out.hyper(c.epoch) // every successful write is already stable
	case opCreate, opRemove, opRename, opSetAttr:
		f, st := c.stat(c.current)
		if st != ok {
			return st
		}
		if f.ReadOnly {
			return readOnly
		}
		if op == opSetAttr {
			id := c.d.stateID()
			v, st := c.d.changes()
			if st != ok {
				return st
			}
			if v.mask.has(4) {
				if st := c.checkState(id, 2); st != ok {
					return st
				}
			}
			if st := v.apply(store, f); st != ok {
				return st
			}
			c.out.bitmap(v.mask)
			return ok
		}
		if !f.IsDir() {
			return notDir
		}
		return c.edit(store, f, op)
	default:
		return notSupported
	}
	return ok
}

func (c *compound) edit(store files.FS, dir files.Entry, op uint32) uint32 {
	if op == opCreate && c.d.uint() != 2 {
		return badType // regular files use OPEN, no links or device nodes
	}
	name, st := c.d.component()
	if st != ok {
		return st
	}
	switch op {
	case opCreate:
		attrs, st := c.d.changes()
		if st != ok {
			return st
		}
		if attrs.mask.has(4) {
			return isDir
		}
		entry, st := c.create(store, name, true, attrs)
		if st != ok {
			return st
		}
		c.changeInfo(dir)
		c.out.bitmap(attrs.mask)
		c.selectFile(entry.Instance)
	case opRemove:
		f, err := store.Stat(name)
		if err != nil {
			return status(err)
		}
		how := uintptr(fs.HostUnlink)
		if f.IsDir() {
			how = fs.HostRmdir
		}
		if _, err := store(how, name, 0, nil); err != nil {
			return status(err)
		}
		c.changeInfo(dir)
	case opRename:
		if c.saved == 0 {
			return noFileHandle
		}
		dest, st := c.d.component()
		if st != ok {
			return st
		}
		src, st := c.stat(c.saved)
		if st != ok {
			return st
		}
		if src.Instance>>fs.ShareShift != dir.Instance>>fs.ShareShift {
			return crossDevice
		}
		if !src.IsDir() {
			return notDir
		}
		if _, err := c.store.OnMount(c.saved)(fs.HostReplace, name, uint64(c.current), append([]byte(dest), 0)); err != nil {
			return status(err)
		}
		c.changeInfo(src)
		c.changeInfo(dir)
	}
	return ok
}

func (c *compound) create(parent files.FS, name string, dir bool, attrs changes) (files.Entry, uint32) {
	op, mode := uintptr(fs.HostCreate), uint64(0644)
	if dir {
		op, mode = fs.HostMkdir, 0755
	}
	if attrs.mask.has(33) {
		mode = attrs.mode
	}
	if _, err := parent(op, name, mode, nil); err != nil {
		return files.Entry{}, status(err)
	}
	f, err := parent.Stat(name)
	if err != nil {
		return f, status(err)
	}
	// The creation transaction has already set the mode and zero size.
	attrs.mask[1] &^= 1 << (33 - 32)
	if attrs.size == 0 {
		attrs.mask[0] &^= 1 << 4
	}
	if attrs.mask != (bitmap{}) {
		if st := attrs.apply(c.store.OnMount(f.Instance), f); st != ok {
			return f, st
		}
	}
	return f, ok
}

func (c *compound) changeInfo(before files.Entry) {
	after, _ := c.stat(before.Instance)
	c.out.boolean(false) // local edits may occur between the two host calls
	c.out.hyper(change(before))
	c.out.hyper(change(after))
}

func (c *compound) readDir(store files.FS) uint32 {
	cookie, verifier := c.d.hyper(), c.d.hyper()
	dircount, maxcount := c.d.uint(), c.d.uint()
	mask, _ := c.d.bitmap()
	if c.d.bad {
		return badXDR
	}
	dir, st := c.stat(c.current)
	if st != ok {
		return st
	}
	if !dir.IsDir() {
		return notDir
	}
	token := c.epoch ^ change(dir) ^ uint64(dir.Instance)<<32
	var start uint64
	if cookie != 0 {
		if cookie < 3 || verifier != token {
			return badCookie
		}
		start = cookie - 2
	}
	budget := min(int(maxcount), c.limit-len(c.out)-c.reserveNext())
	if budget < 16 {
		return tooSmall
	}
	end := len(c.out) + budget
	c.out.hyper(token)
	at := start
	dirBytes := 0
	eof := false
	const page = 64
pages:
	for {
		items, err := store.ReadDir("", at, page)
		if err != nil {
			return status(err)
		}
		for _, f := range items {
			pos := len(c.out)
			c.out.boolean(true)
			c.out.hyper(at + 3) // cookies 1 and 2 are reserved
			c.out.opaque([]byte(f.Name()))
			dirBytes += len(c.out) - pos
			if st := c.attributes(&c.out, f, mask); st != ok {
				if !mask.has(11) {
					return st
				}
				c.out.bitmap(bits(11))
				c.out.uint(4)
				c.out.uint(st)
			}
			if len(c.out)+8 > end || at > start && dircount != 0 && dirBytes > int(dircount) {
				if at == start {
					return tooSmall
				}
				c.out = c.out[:pos]
				break pages
			}
			at++
		}
		if len(items) < page {
			eof = true
			break
		}
	}
	c.out.boolean(false)
	c.out.boolean(eof)
	return ok
}
