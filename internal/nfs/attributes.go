package nfs

import (
	"bytes"
	"encoding/binary"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Bit positions within fattr4, in wire order (RFC 7863).
var (
	supported = bits(0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 15, 17, 18, 19, 20, 21, 22, 23, 26, 27, 28, 29, 30, 31,
		33, 34, 35, 36, 37, 42, 43, 44, 45, 47, 51, 52, 53, 54, 55, 75)
	spaceAttrs     = bits(21, 22, 23, 29, 42, 43, 44)
	settable       = bits(4, 33, 54)
	exclusiveAttrs = bits(33, 54)
)

func (s *Server) handle(id uint32) []byte {
	var b [12]byte
	binary.BigEndian.PutUint64(b[:], s.epoch)
	binary.BigEndian.PutUint32(b[8:], id)
	return b[:]
}

func change(f files.Entry) uint64 {
	// A change on the underlying mount can come from the local console
	// or SFTP too. Directory timestamps alone do not reflect these edits.
	return uint64(f.Change)
}

func (e *encoder) timestamp(ns int64) {
	t := time.Unix(0, ns)
	e.hyper(uint64(t.Unix()))
	e.uint(uint32(t.Nanosecond()))
}

func (c *compound) attributes(out *encoder, f files.Entry, request bitmap) uint32 {
	if request.has(48) || request.has(54) {
		return invalid // write-only settime attributes
	}
	mask := request.intersect(supported)
	var space files.Space
	if mask.intersect(spaceAttrs) != (bitmap{}) {
		var err error
		space, err = c.store.OnMount(f.Instance).Space("")
		if err != nil {
			return status(err)
		}
	}
	out.bitmap(mask)
	at := out.reserve()
	for i := range 96 {
		if !mask.has(i) {
			continue
		}
		switch i {
		case 0: // supported_attrs
			out.bitmap(supported)
		case 1: // type
			if f.IsDir() {
				out.uint(2)
			} else {
				out.uint(1)
			}
		case 2: // fh_expire_type
			out.uint(2) // FH4_VOLATILE_ANY
		case 3: // change
			out.hyper(change(f))
		case 4: // size
			out.hyper(uint64(f.Size()))
		case 5, 6, 7, 11: // link, symlink, named_attr, rdattr_error
			out.uint(0)
		case 8: // fsid
			out.hyper(c.epoch)
			out.hyper(uint64(f.Instance>>fs.ShareShift) + 1)
		case 9, 15, 17, 18, 26, 34: // unique, settime, case preserving, restricted chown, homogeneous, no_trunc
			out.boolean(true)
		case 10:
			out.uint(leaseSeconds)
		case 19:
			out.opaque(c.handle(f.Instance))
		case 20, 55: // fileid, mounted_on_fileid
			out.hyper(uint64(f.Instance))
		case 21, 22:
			out.hyper(space.FilesFree)
		case 23:
			out.hyper(space.Files)
		case 27: // maxfilesize
			out.hyper(1<<63 - 1)
		case 28: // maxlink
			out.uint(1)
		case 29:
			out.uint(uint32(space.MaxName))
		case 30, 31: // maxread, maxwrite
			out.hyper(maxIO)
		case 33:
			mode := uint32(f.Mode().Perm())
			if f.ReadOnly {
				mode &^= 0222
			}
			out.uint(mode)
		case 35:
			if f.IsDir() {
				out.uint(2)
			} else {
				out.uint(1)
			}
		case 36, 37: // owner, owner_group: one identity per share
			out.opaque([]byte("0"))
		case 42, 43:
			out.hyper(space.Free * fs.BlockSize)
		case 44:
			out.hyper(space.Blocks * fs.BlockSize)
		case 45:
			out.hyper((uint64(f.Size()) + 511) &^ 511)
		case 47, 52, 53: // access, metadata and modification time
			out.timestamp(f.Modified)
		case 51: // time_delta
			out.hyper(0)
			out.uint(1)
		case 75:
			out.bitmap(exclusiveAttrs)
		}
	}
	out.set(at, uint32(len(*out)-at-4))
	return ok
}

func (c *compound) verify(f files.Entry, negate bool) uint32 {
	mask, extra := c.d.bitmap()
	data := c.d.opaque(maxRecord)
	if c.d.bad {
		return badXDR
	}
	if extra || mask.intersect(supported) != mask {
		return attrNotSupported
	}
	if mask.has(11) {
		return invalid
	}
	var attrs encoder
	if st := c.attributes(&attrs, f, mask); st != ok {
		return st
	}
	d := decoder{b: attrs}
	d.bitmap()
	if bytes.Equal(d.opaque(maxRecord), data) {
		if negate {
			return same
		}
	} else if !negate {
		return notSame
	}
	return ok
}

type changes struct {
	mask       bitmap
	mode, size uint64
	modified   int64
}

func (d *decoder) changes() (changes, uint32) {
	mask, extra := d.bitmap()
	a := decoder{b: d.opaque(maxRecord)}
	v := changes{mask: mask}
	if d.bad {
		return v, badXDR
	}
	if extra || mask.intersect(settable) != mask {
		if mask.has(36) || mask.has(37) {
			return v, badOwner
		}
		return v, attrNotSupported
	}
	if mask.has(4) {
		v.size = a.hyper()
		if v.size > 1<<63-1 {
			return v, tooLarge
		}
	}
	if mask.has(33) {
		v.mode = uint64(a.uint())
		if v.mode&^0777 != 0 {
			return v, invalid
		}
	}
	if mask.has(54) {
		switch a.uint() {
		case 0:
			v.modified = time.Now().UnixNano()
		case 1:
			sec, nsec := a.hyper(), a.uint()
			if nsec >= 1e9 || sec > (1<<63-1-uint64(nsec))/1e9 {
				return v, invalid
			}
			v.modified = int64(sec*1e9 + uint64(nsec))
		default:
			return v, badXDR
		}
	}
	if !a.done() {
		return v, badXDR
	}
	return v, ok
}

func (v changes) apply(store files.FS, f files.Entry) uint32 {
	if v.mask.has(4) {
		if f.IsDir() {
			return isDir
		}
		if _, err := store(fs.HostResize, "", v.size, nil); err != nil {
			return status(err)
		}
	}
	if v.mask.has(33) || v.mask.has(54) {
		mode, when := uint64(f.Mode().Perm()), f.Modified
		if v.mask.has(33) {
			mode = v.mode
		}
		if v.mask.has(54) {
			when = v.modified
		} else if v.mask.has(4) {
			when = time.Now().UnixNano()
		}
		return status(store.Attributes("", mode, time.Unix(0, when)))
	}
	return ok
}
