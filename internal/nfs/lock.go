package nfs

import "github.com/adrianliechti/capybara/internal/fs"

func (s *Server) held(o *openFile) bool {
	return s.locks.Held(int(o.file), int(o.id.key))
}

func (c *compound) freeState() uint32 {
	o, st := c.findState(c.d.stateID(), false)
	if st != ok {
		return st
	}
	if o.parent == nil || c.held(o) {
		return locksHeld
	}
	delete(c.opens, o.id.key)
	return ok
}

func (c *compound) lock(op uint32) uint32 {
	if op == opLockT {
		if f, st := c.stat(c.current); st != ok {
			return st
		} else if f.IsDir() {
			return isDir
		}
	}
	kind := c.d.uint()
	if kind < 1 || kind > 4 {
		return invalid
	}
	if op == opLock && c.d.boolean() {
		return noGrace
	}
	var o, opened *openFile
	var st uint32
	if op == opLockU {
		c.d.uint()
		o, st = c.findState(c.d.stateID(), true)
		if st != ok {
			return st
		}
	}
	start, length := c.d.hyper(), c.d.hyper()
	if length == 0 || start == ^uint64(0) {
		return invalid
	}
	end := start + length
	if length == ^uint64(0) {
		end = length
	} else if end <= start {
		return badRange
	}
	var owner string
	if op == opLockT || op == opLock && c.d.boolean() {
		if op == opLock {
			c.d.uint()
			opened, st = c.findState(c.d.stateID(), true)
			if st != ok {
				return st
			}
			if opened.parent != nil {
				return badState
			}
			c.d.uint()
		}
		c.d.hyper()
		owner = string(c.d.opaque(1024))
		if owner == "" {
			return invalid
		}
		for _, other := range c.opens {
			if other.parent != nil && other.file == c.current && other.client == c.session.client && other.owner == owner {
				o = other
				break
			}
		}
	} else if op == opLock {
		o, st = c.findState(c.d.stateID(), true)
		c.d.uint()
		if st != ok {
			return st
		}
	}
	if c.d.bad {
		return badXDR
	}
	r := fs.RecordLock{File: int(c.current), Start: start, End: end, Write: kind == 2 || kind == 4}
	if o != nil {
		if o.parent == nil {
			return badState
		}
		opened = o.parent
		r.Owner = int(o.id.key)
	}
	if op == opLock {
		if opened == nil || r.Write && opened.access&2 == 0 || !r.Write && opened.access&1 == 0 {
			return openMode
		}
	}
	if op != opLockU {
		if conflict, found := c.locks.Conflict(r); found {
			other := c.opens[uint64(conflict.Owner)]
			c.out.hyper(conflict.Start)
			n := conflict.End - conflict.Start
			if conflict.End == ^uint64(0) {
				n = conflict.End
			}
			c.out.hyper(n)
			if conflict.Write {
				c.out.uint(2)
			} else {
				c.out.uint(1)
			}
			c.out.hyper(other.client.id)
			c.out.opaque([]byte(other.owner))
			return denied
		}
		if op == opLockT {
			return ok
		}
	}
	fresh := o == nil
	if fresh {
		if len(c.opens) >= maxOpens {
			return resource
		}
		o = c.newState(owner)
		o.parent = opened
		r.Owner = int(o.id.key)
	}
	if c.locks.Change(r, op == opLockU) != fs.OK {
		if fresh {
			delete(c.opens, o.id.key)
		}
		return resource
	}
	c.giveState(o)
	return ok
}
