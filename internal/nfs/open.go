package nfs

import (
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

// Stateids are scoped to a client, a file and this incarnation of
// the export. The key distinguishes open owners and lock owners.
type stateID struct {
	seq, boot uint32
	key       uint64
}

type openFile struct {
	id           stateID
	client       *client
	file         uint32
	owner        string
	access, deny uint32
	parent       *openFile // non-nil only for a byte-range lock owner
}

func (d *decoder) stateID() stateID { return stateID{d.uint(), d.uint(), d.hyper()} }

func (c *compound) giveState(o *openFile) {
	id := stateID{seq: ^uint32(0)} // CLOSE returns the invalid stateid
	if o != nil {
		o.id.seq++
		if o.id.seq == 0 {
			o.id.seq++
		}
		id = o.id
	}
	c.out.uint(id.seq)
	c.out.uint(id.boot)
	c.out.hyper(id.key)
	c.state = id
}

func (c *compound) newState(owner string) *openFile {
	c.next++
	o := &openFile{client: c.session.client, file: c.current, owner: owner,
		id: stateID{boot: uint32(c.epoch), key: c.next}}
	c.opens[o.id.key] = o
	return o
}

func (c *compound) findState(id stateID, match bool) (*openFile, uint32) {
	if c.d.bad {
		return nil, badXDR
	}
	if id == (stateID{seq: 1}) && match {
		id = c.state
	}
	if id.key == 0 || id.key == ^uint64(0) {
		return nil, badState
	}
	if id.boot != uint32(c.epoch) {
		return nil, staleState
	}
	o := c.opens[id.key]
	if o == nil || o.client != c.session.client || match && o.file != c.current {
		return nil, badState
	}
	if id.seq != 0 && id.seq != o.id.seq {
		if int32(id.seq-o.id.seq) < 0 {
			return nil, oldState
		}
		return nil, badState
	}
	return o, ok
}

func (c *compound) checkState(id stateID, how uint32) uint32 {
	if id == (stateID{}) || id == (stateID{^uint32(0), ^uint32(0), ^uint64(0)}) {
		for _, o := range c.opens {
			if o.file == c.current && o.deny&how != 0 {
				return locked
			}
		}
		return ok
	}
	o, st := c.findState(id, true)
	if st != ok {
		return st
	}
	if o.parent != nil {
		o = o.parent
	}
	if o.access&how == 0 {
		return openMode
	}
	return ok
}

func (c *compound) open(store files.FS) uint32 {
	c.d.uint() // v4.1+ uses slot sequencing
	share, deny := c.d.uint(), c.d.uint()
	c.d.hyper() // owner is always relative to the session's clientid
	owner := string(c.d.opaque(1024))
	creating := c.d.boolean()
	var attrs changes
	var how uint32
	var verifier uint64
	var st uint32
	if creating {
		how = c.d.uint()
		if how > 3 {
			return badXDR
		}
		if how >= 2 {
			verifier = c.d.hyper()
		}
		if how != 2 {
			attrs, st = c.d.changes()
			if st != ok {
				return st
			}
			if how == 3 && attrs.mask.intersect(exclusiveAttrs) != attrs.mask {
				return invalid
			}
		}
	}
	var name string
	switch c.d.uint() {
	case 0: // CLAIM_NULL
		name, st = c.d.component()
		if st != ok {
			return st
		}
	case 1:
		return noGrace
	case 4: // CLAIM_FH
		if creating {
			return invalid
		}
	default:
		return notSupported
	}
	if c.d.bad {
		return badXDR
	}
	if share&3 == 0 || share&^0x3ff03 != 0 || deny > 3 || owner == "" {
		return invalid
	}
	share &= 3 // no delegations
	if attrs.mask.has(4) && share&2 == 0 {
		return openMode
	}
	dir, st := c.stat(c.current)
	if st != ok {
		return st
	}
	if dir.ReadOnly && (creating || share&2 != 0) {
		return readOnly
	}
	f := dir
	var applied bitmap
	if name != "" {
		if !dir.IsDir() {
			return notDir
		}
		var err error
		f, err = store.Stat(name)
		switch {
		case status(err) == noEnt && creating:
			if len(c.opens) >= maxOpens {
				return resource
			}
			f, st = c.create(store, name, false, attrs)
			if st != ok {
				return st
			}
			applied = attrs.mask
			if how >= 2 {
				c.exclusive[f.Instance%uint32(len(c.exclusive))] = exclusive{f.Instance, verifier}
			}
		case err != nil:
			return status(err)
		case creating && how != 0:
			if how == 1 || c.exclusive[f.Instance%uint32(len(c.exclusive))] != (exclusive{f.Instance, verifier}) {
				return exists
			}
			applied = attrs.mask
		}
	}
	if f.IsDir() {
		return isDir
	}
	var found *openFile
	for _, o := range c.opens {
		if o.parent != nil || o.file != f.Instance {
			continue
		}
		if o.client == c.session.client && o.owner == owner {
			found = o
		} else if share&o.deny != 0 || deny&o.access != 0 {
			return shareDenied
		}
	}
	if found == nil && len(c.opens) >= maxOpens {
		return resource
	}
	// UNCHECKED4 does not change attributes of an existing file,
	// except an explicit request to truncate to zero.
	if creating && how == 0 && attrs.mask.has(4) && attrs.size == 0 && !applied.has(4) {
		if _, err := c.store.OnMount(f.Instance)(fs.HostResize, "", 0, nil); err != nil {
			return status(err)
		}
		applied = bits(4)
	}
	c.selectFile(f.Instance)
	if found == nil {
		found = c.newState(owner)
	}
	found.access |= share
	found.deny |= deny
	c.giveState(found)
	if name != "" {
		c.changeInfo(dir)
	} else {
		c.out.boolean(false)
		c.out.hyper(0)
		c.out.hyper(0)
	}
	c.out.uint(4) // OPEN4_RESULT_LOCKTYPE_POSIX
	c.out.bitmap(applied)
	c.out.uint(0) // no delegation
	return ok
}

type exclusive struct {
	file     uint32
	verifier uint64
}

func (c *compound) closeOrDowngrade(op uint32) uint32 {
	if op == opClose {
		c.d.uint()
	}
	o, st := c.findState(c.d.stateID(), true)
	if st != ok {
		return st
	}
	if o.parent != nil {
		return badState
	}
	if op == opOpenDowngrade {
		c.d.uint()
		share, deny := c.d.uint()&3, c.d.uint()
		if c.d.bad {
			return badXDR
		}
		if share == 0 || share&^o.access != 0 || deny&^o.deny != 0 {
			return invalid
		}
		o.access, o.deny = share, deny
		c.giveState(o)
		return ok
	}
	for _, l := range c.opens {
		if l.parent == o && c.held(l) {
			return locksHeld
		}
	}
	for id, l := range c.opens {
		if l.parent == o || l == o {
			delete(c.opens, id)
		}
	}
	c.giveState(nil)
	return ok
}
