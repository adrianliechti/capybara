package nfs

import (
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

func (c *compound) io(store files.FS, op uint32) uint32 {
	id, off := c.d.stateID(), c.d.hyper()
	how := uint32(1)
	if op == opWrite {
		how = 2
	}
	if c.d.bad {
		return badXDR
	}
	if st := c.checkState(id, how); st != ok {
		return st
	}
	f, st := c.stat(c.current)
	if st != ok {
		return st
	}
	if f.IsDir() {
		return isDir
	}
	size := uint64(f.Size())
	switch op {
	case opIOAdvise:
		c.d.hyper()
		c.d.bitmap()
		c.out.uint(0) // no optional hints accepted
	case opSeek:
		what := c.d.uint()
		if what > 1 {
			return invalid
		}
		if off > size {
			return nxio
		}
		// The host API exposes a dense byte stream. RFC 7862 requires
		// the virtual hole at EOF even without sparse extent reporting.
		if what == 1 {
			off = size
		}
		c.out.boolean(off == size)
		c.out.hyper(off)
	case opWrite:
		if f.ReadOnly {
			return readOnly
		}
		stable := c.d.uint()
		data := c.d.opaque(maxRecord)
		if c.d.bad {
			return badXDR
		}
		if stable > 2 {
			return invalid
		}
		if off > 1<<63-1-uint64(len(data)) {
			return tooLarge
		}
		n := 0
		if len(data) > 0 {
			var err error
			n, err = store(fs.HostWrite, "", off, data[:min(len(data), maxIO)])
			if err != nil {
				return status(err)
			}
		}
		c.out.uint(uint32(n))
		c.out.uint(2) // FILE_SYNC4
		c.out.hyper(c.epoch)
	case opRead, opReadPlus:
		count := min(c.d.uint(), maxIO)
		if c.d.bad {
			return badXDR
		}
		room := c.limit - len(c.out) - c.reserveNext() - 24
		n := min(uint64(count), uint64(max(room, 0)&^3), size-min(size, off))
		buf := make([]byte, n)
		if n > 0 {
			got, err := store(fs.HostRead, "", off, buf)
			if err != nil {
				return status(err)
			}
			buf = buf[:got]
		}
		c.out.boolean(off >= size || uint64(len(buf)) >= size-off)
		if op == opReadPlus {
			if len(buf) == 0 {
				c.out.uint(0)
				return ok
			}
			c.out.uint(1) // a single NFS4_CONTENT_DATA segment
			c.out.uint(0)
			c.out.hyper(off)
		}
		c.out.opaque(buf)
	}
	return ok
}
