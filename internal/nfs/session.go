package nfs

import (
	"crypto/sha256"
	"encoding/binary"
	"net/netip"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
)

const (
	maxClients  = 8
	maxSessions = 8
	maxSlots    = 8
	maxOpens    = 1024
	replyHeader = 24 // RPC accepted reply, excluding the record marker
)

// Each session has independent replay slots. Keep the complete body even
// for cachethis=false. A lost reply must never repeat a create or a write.
type slot struct {
	seq    uint32
	digest [32]byte
	reply  []byte
}

type client struct {
	peer         netip.Addr
	id, verifier uint64
	owner        string
	last         time.Time
	create       slot
	reclaimed    bool
}

type sessionID [16]byte

type session struct {
	id     sessionID
	client *client
	fore   channel
	slots  []slot
}

type channel struct {
	request, reply, cached, operations, slots uint32
}

func (d *decoder) channel() channel {
	d.uint() // header padding
	a := channel{d.uint(), d.uint(), d.uint(), d.uint(), d.uint()}
	d.take(d.count(1) * 4) // RDMA inbound read depth
	a.request = min(a.request, maxRecord)
	a.reply = min(a.reply, maxRecord)
	a.cached = min(a.cached, a.reply)
	return a
}

func (e *encoder) channel(a channel) {
	e.uint(0)
	e.uint(a.request)
	e.uint(a.reply)
	e.uint(a.cached)
	e.uint(a.operations)
	e.uint(a.slots)
	e.uint(0)
}

type compound struct {
	peer  netip.Addr
	store files.FS
	*Server
	d                 decoder
	out               encoder
	data              []byte
	size, limit       int
	count, index      uint32
	session           *session
	slot              *slot
	replay            []byte
	current, saved    uint32
	state, savedState stateID
}

func (s *Server) compound(body []byte, size int, peer netip.Addr, store files.FS) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for _, cl := range s.clients {
		if now.Sub(cl.last) >= leaseSeconds*time.Second {
			s.expire(cl)
		}
	}
	c := compound{Server: s, store: store, peer: peer, d: decoder{b: body}, data: body, size: size, limit: maxRecord - replyHeader}
	tag := c.d.opaque(1024)
	minor := c.d.uint()
	c.count = c.d.uint()
	result := c.out.reserve()
	c.out.opaque(tag)
	count := c.out.reserve()
	switch {
	case c.d.bad:
		c.out.set(result, badXDR)
	case minor != 2:
		c.out.set(result, minorMismatch)
	default:
		for c.index = 0; c.index < c.count; c.index++ {
			op := c.d.uint()
			if op < opAccess || op > opClone {
				op = opIllegal
			}
			c.out.uint(op)
			code := c.out.reserve()
			st := c.operation(op)
			if c.replay != nil {
				return c.replay
			}
			if c.d.bad {
				st = badXDR
			}
			if len(c.out)+c.reserveNext() > c.limit {
				st = c.overflow()
			}
			if st != ok && !(st == denied && (op == opLock || op == opLockT)) {
				c.out = c.out[:code+4]
				if op == opSetAttr {
					c.out.uint(0) // attrsset is present even on failure
				}
			}
			c.out.set(code, st)
			c.out.set(count, c.index+1)
			if st != ok {
				c.out.set(result, st)
				break
			}
		}
	}
	if c.slot != nil {
		c.slot.reply = c.out
	}
	return c.out
}

func (c *compound) reserveNext() int {
	if c.index+1 < c.count {
		return 12 // room for an error on the next operation
	}
	return 0
}

func (c *compound) overflow() uint32 {
	if c.session != nil && c.limit < int(c.session.fore.reply)-replyHeader {
		return cacheTooSmall
	}
	return replyTooBig
}

func (c *compound) operation(op uint32) uint32 {
	if op == opIllegal {
		return illegal
	}
	if op == opSequence {
		if c.index != 0 {
			return sequencePosition
		}
		return c.sequence()
	}
	switch op {
	case opExchangeID, opCreateSession, opBindConn, opDestroyClientID:
		if c.count != 1 {
			return notOnlyOp
		}
	case opDestroySession:
		if c.session == nil && c.count != 1 {
			return notOnlyOp
		}
	default:
		if c.session == nil {
			return notInSession
		}
	}
	switch op {
	case opExchangeID:
		return c.exchange()
	case opCreateSession:
		return c.createSession()
	case opBindConn, opDestroySession:
		id := c.d.sessionID()
		dir := uint32(0)
		if op == opBindConn {
			dir = c.d.uint()
			c.d.boolean()
		}
		if c.d.bad {
			return badXDR
		}
		sess := c.sessions[id]
		if sess == nil || sess.client.peer != c.peer {
			return badSession
		}
		if op == opDestroySession {
			if sess == c.session && c.index+1 != c.count {
				return notOnlyOp
			}
			delete(c.sessions, id)
			return ok
		}
		if dir != 1 && dir != 3 {
			return notSupported // fore channel only
		}
		c.out = append(c.out, id[:]...)
		c.out.uint(1)
		c.out.boolean(false)
		return ok
	case opDestroyClientID:
		id := c.d.hyper()
		if c.d.bad {
			return badXDR
		}
		if c.clients[id] == nil || c.clients[id].peer != c.peer {
			return staleClient
		}
		for _, s := range c.sessions {
			if s.client.id == id {
				return clientBusy
			}
		}
		for _, o := range c.opens {
			if o.client.id == id {
				return clientBusy
			}
		}
		delete(c.clients, id)
		return ok
	case opReclaimComplete:
		one := c.d.boolean()
		if c.d.bad {
			return badXDR
		}
		if one && c.current == 0 {
			return noFileHandle
		}
		if c.session.client.reclaimed {
			return completeAlready
		}
		c.session.client.reclaimed = true
		return ok
	case opTestStateID:
		n := c.d.count(maxOpens)
		c.out.uint(n)
		for range n {
			_, st := c.findState(c.d.stateID(), false)
			c.out.uint(st)
		}
		return ok
	case opFreeStateID:
		return c.freeState()
	}
	// Ensure results of non-idempotent operations fit before executing.
	// Variable-size results below are from read-only operations.
	if len(c.out)+80+c.reserveNext() > c.limit {
		return c.overflow()
	}
	return c.fileOp(op)
}

func (s *Server) expire(cl *client) {
	for id, sess := range s.sessions {
		if sess.client == cl {
			delete(s.sessions, id)
		}
	}
	for id, o := range s.opens {
		if o.client == cl {
			if o.parent != nil {
				s.locks.Release(int(o.file), int(o.id.key))
			}
			delete(s.opens, id)
		}
	}
	delete(s.clients, cl.id)
}

func (c *compound) exchange() uint32 {
	verifier := c.d.hyper()
	owner := string(c.d.opaque(1024))
	flags := c.d.uint()
	protection := c.d.uint()
	if protection != 0 {
		return notSupported // SP4_NONE
	}
	if c.d.count(1) != 0 {
		c.d.opaque(1024)
		c.d.opaque(1024)
		c.d.take(12)
	}
	if !c.d.done() {
		return badXDR
	}
	if owner == "" {
		return invalid
	}
	var cl *client
	const update = 1 << 30
	resultFlags := uint32(0x10000) // EXCHGID4_FLAG_USE_NON_PNFS
	for _, old := range c.clients {
		if old.peer == c.peer && old.owner == owner && old.verifier == verifier {
			cl = old
			if old.create.reply != nil {
				resultFlags |= 1 << 31 // EXCHGID4_FLAG_CONFIRMED_R
			}
		}
	}
	if cl == nil {
		if flags&update != 0 {
			return noEnt
		}
		if len(c.clients) >= maxClients {
			return resource
		}
		c.next++
		cl = &client{id: c.next, peer: c.peer, owner: owner, verifier: verifier}
		c.clients[cl.id] = cl
	}
	cl.last = time.Now()
	c.out.hyper(cl.id)
	c.out.uint(cl.create.seq + 1)
	c.out.uint(resultFlags)
	c.out.uint(0)
	c.out.hyper(c.epoch)
	var id [8]byte
	binary.BigEndian.PutUint64(id[:], c.epoch)
	c.out.opaque(id[:])
	c.out.opaque(id[:])
	c.out.uint(0) // no implementation ID
	return ok
}

func (d *decoder) sessionID() (id sessionID) {
	copy(id[:], d.take(16))
	return
}

func (c *compound) createSession() uint32 {
	id, seq := c.d.hyper(), c.d.uint()
	c.d.uint() // no persistence, back channel, or RDMA
	fore, back := c.d.channel(), c.d.channel()
	// RFC 8881 section 18.36 keeps both of these offers unchanged
	// on the backchannel, even when we decline callbacks.
	fore.operations = min(fore.operations, maxOperations)
	fore.slots = min(fore.slots, maxSlots)
	c.d.uint()
	for range c.d.count(16) {
		switch c.d.uint() {
		case 0:
		case authSys:
			c.d.sysAuth()
		case 6:
			c.d.uint()
			c.d.opaque(1024)
			c.d.opaque(1024)
		default:
			return invalid
		}
	}
	if !c.d.done() {
		return badXDR
	}
	cl := c.clients[id]
	if cl == nil || cl.peer != c.peer {
		return staleClient
	}
	if fore.slots == 0 || fore.operations < 2 || fore.request < 1024 || fore.reply < 1024 {
		return tooSmall
	}
	if st := c.begin(&cl.create, seq); st != ok || c.replay != nil {
		return st
	}
	// Confirming a rebooted client invalidates the old incarnation.
	for _, old := range c.clients {
		if old != cl && old.peer == cl.peer && old.owner == cl.owner && old.create.reply != nil {
			c.expire(old)
		}
	}
	if len(c.sessions) >= maxSessions {
		return resource
	}
	c.next++
	sess := &session{client: cl, fore: fore, slots: make([]slot, fore.slots)}
	binary.BigEndian.PutUint64(sess.id[:], c.epoch)
	binary.BigEndian.PutUint64(sess.id[8:], c.next)
	c.sessions[sess.id] = sess
	cl.last = time.Now()
	c.out = append(c.out, sess.id[:]...)
	c.out.uint(seq)
	c.out.uint(0)
	c.out.channel(fore)
	c.out.channel(back)
	return ok
}

func (c *compound) begin(sl *slot, seq uint32) uint32 {
	digest := sha256.Sum256(c.data)
	if sl.reply != nil && seq == sl.seq {
		if digest != sl.digest {
			return falseRetry
		}
		c.replay = sl.reply
		return ok
	}
	if seq != sl.seq+1 {
		return sequenceMisordered
	}
	sl.seq, sl.digest = seq, digest
	c.slot = sl
	return ok
}

func (c *compound) sequence() uint32 {
	id := c.d.sessionID()
	seq, which, high, cache := c.d.uint(), c.d.uint(), c.d.uint(), c.d.boolean()
	if c.d.bad {
		return badXDR
	}
	sess := c.sessions[id]
	if sess == nil || sess.client.peer != c.peer {
		return badSession
	}
	a := sess.fore
	switch {
	case which >= a.slots:
		return badSlot
	case high < which:
		return badHighSlot
	case c.count > a.operations:
		return tooManyOps
	case c.size > int(a.request):
		return requestTooBig
	}
	limit := int(a.reply) - replyHeader
	if cache {
		limit = int(a.cached) - replyHeader
	}
	if len(c.out)+36+c.reserveNext() > limit {
		if cache {
			return cacheTooSmall
		}
		return replyTooBig
	}
	if st := c.begin(&sess.slots[which], seq); st != ok {
		return st
	}
	c.session, c.limit = sess, limit
	sess.client.last = time.Now()
	c.out = append(c.out, id[:]...)
	c.out.uint(seq)
	c.out.uint(which)
	c.out.uint(a.slots - 1)
	c.out.uint(a.slots - 1)
	c.out.uint(0)
	return ok
}
