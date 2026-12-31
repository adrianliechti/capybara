package compositor

import (
	"errors"
	"fmt"
	"net"

	"github.com/adrianliechti/capybara/desktop/wire"
)

// object is something that a client has a number for.
type object interface {
	// request handles a message to it.
	request(c *client, m *wire.Message)
}

// closer is an object that has to know when it goes.
type closer interface{ gone(c *client) }

type client struct {
	server  *Server
	conn    *wire.Conn
	pid     int
	objects map[uint32]object
	server_ uint32 // the next number of an object that the server makes
	failed  bool
	output  []uint32 // its wl_output objects

	pointers  []*pointer
	keyboards []*keyboard
	devices   []*dataDevice
}

var errProtocol = errors.New("protocol error")

func (s *Server) serve(sock *net.UnixConn) {
	c := &client{server: s, conn: wire.NewConn(sock), objects: map[uint32]object{}, server_: 0xff000000}
	c.pid = c.conn.Peer()
	c.objects[1] = display{}
	s.mu.Lock()
	s.clients[c] = true
	s.mu.Unlock()
	for {
		m, err := c.conn.Read()
		if err != nil {
			break
		}
		s.mu.Lock()
		c.handle(m)
		s.mu.Unlock()
		if c.failed {
			break
		}
	}
	s.mu.Lock()
	c.conn.Close()
	delete(s.clients, c)
	// Windows go before what they are made of.
	for _, o := range c.objects {
		if t, ok := o.(*window); ok {
			t.gone(c)
		}
	}
	for _, o := range c.objects {
		if g, ok := o.(closer); ok {
			g.gone(c)
		}
	}
	c.objects = nil
	s.change()
	s.mu.Unlock()
	c.conn.Drop()
}

func (c *client) handle(m *wire.Message) {
	o := c.objects[m.Object]
	if o == nil {
		// It may have gone while the message was on its way, but only if the
		// server made it.
		if m.Object < 0xff000000 {
			c.fail(1, 0, "invalid object %d", m.Object)
		}
		return
	}
	o.request(c, m)
	if err := m.Err(); err != nil && !c.failed {
		c.fail(m.Object, 1, "%v", err)
	}
}

// fail ends the client after a request that no program should make.
func (c *client) fail(object, code uint32, format string, args ...any) {
	if c.failed {
		return
	}
	c.failed = true
	text := fmt.Sprintf(format, args...)
	c.server.logf("client %d: object %d, code %d: %s", c.pid, object, code, text)
	c.conn.Send(wire.New(1, 0).Uint(object).Uint(code).String(text))
}

func (c *client) add(id uint32, o object) bool {
	if id == 0 || id >= 0xff000000 || c.objects[id] != nil {
		c.fail(1, 0, "invalid new object %d", id)
		return false
	}
	c.objects[id] = o
	return true
}

// create gives a number to an object of the server.
func (c *client) create(o object) uint32 {
	id := c.server_
	c.server_++
	c.objects[id] = o
	return id
}

// remove frees a number.
func (c *client) remove(id uint32) {
	if c.objects == nil {
		return
	}
	delete(c.objects, id)
	if id < 0xff000000 {
		c.conn.Send(wire.New(1, 1).Uint(id))
	}
}

func (c *client) send(b *wire.Builder) { c.conn.Send(b) }

// get finds an object of a type. Null is no error.
func get[T object](c *client, id uint32) (t T) {
	if id == 0 {
		return
	}
	t, ok := c.objects[id].(T)
	if !ok {
		c.fail(1, 0, "object %d is not a %T", id, t)
	}
	return t
}

// callback waits for something to happen once.
type callback struct {
	c  *client
	id uint32
}

func (cb *callback) request(*client, *wire.Message) {}

func (cb *callback) done(v uint32) {
	if cb.c.objects != nil && cb.c.objects[cb.id] == object(cb) {
		cb.c.send(wire.New(cb.id, 0).Uint(v))
		cb.c.remove(cb.id)
	}
}

type display struct{}

func (display) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0: // sync
		cb := &callback{c, m.Uint()}
		if c.add(cb.id, cb) {
			cb.done(c.server.serial)
		}
	case 1: // get_registry
		id := m.Uint()
		if !c.add(id, registry{}) {
			return
		}
		for i, g := range globals {
			c.send(wire.New(id, 0).Int(i + 1).String(g.name).Uint(g.version))
		}
	}
}

// global is something that clients can use.
type global struct {
	name    string
	version uint32
	bind    func(c *client, id, version uint32) object
}

var globals []global

func init() {
	simple := func(o object) func(*client, uint32, uint32) object {
		return func(*client, uint32, uint32) object { return o }
	}
	globals = []global{
		{"wl_compositor", 6, simple(compositor{})},
		{"wl_subcompositor", 1, simple(subcompositor{})},
		{"wl_shm", 1, func(c *client, id, _ uint32) object {
			for _, f := range shmFormats {
				c.send(wire.New(id, 0).Uint(f))
			}
			return shm{}
		}},
		{"wl_output", 4, func(c *client, id, version uint32) object {
			o := &wlOutput{id, version}
			c.output = append(c.output, id)
			o.describe(c)
			return o
		}},
		{"wl_seat", 8, func(c *client, id, version uint32) object {
			c.send(wire.New(id, 0).Uint(1 | 2)) // pointer and keyboard
			if version >= 2 {
				c.send(wire.New(id, 1).String("seat0"))
			}
			return &wlSeat{version}
		}},
		{"wl_data_device_manager", 3, func(_ *client, _, version uint32) object { return dataManager{version} }},
		{"xdg_wm_base", 5, func(_ *client, _, version uint32) object { return &wmBase{version: version} }},
		{"zxdg_decoration_manager_v1", 1, simple(decorationManager{})},
		{"wp_viewporter", 1, simple(viewporter{})},
		{"wp_cursor_shape_manager_v1", 1, simple(cursorShapes{})},
	}
}

type registry struct{}

func (registry) request(c *client, m *wire.Message) {
	if m.Op != 0 {
		return
	}
	n, iface, version, id := m.Uint(), m.String(), m.Uint(), m.Uint()
	if m.Err() != nil {
		return
	}
	if n == 0 || int(n) > len(globals) || globals[n-1].name != iface || version == 0 || version > globals[n-1].version {
		c.fail(m.Object, 0, "no global %d %s version %d", n, iface, version)
		return
	}
	if !c.add(id, nop{}) {
		return
	}
	c.objects[id] = globals[n-1].bind(c, id, version)
}

// nop is an object without requests that matter.
type nop struct{}

func (nop) request(*client, *wire.Message) {}

type wlOutput struct{ id, version uint32 }

func (o *wlOutput) request(c *client, m *wire.Message) { // release
	o.gone(c)
	c.remove(o.id)
}

func (o *wlOutput) gone(c *client) {
	for i, id := range c.output {
		if id == o.id {
			c.output = append(c.output[:i:i], c.output[i+1:]...)
			return
		}
	}
}

func (o *wlOutput) describe(c *client) {
	s := c.server
	w, h := s.w*s.scale, s.h*s.scale
	// 96 pixels are an inch.
	mm := func(v int) int { return v * 254 / 960 }
	c.send(wire.New(o.id, 0).Int(0).Int(0).Int(mm(s.w)).Int(mm(s.h)).Int(0).String("Capybara").String("Desktop").Int(0))
	c.send(wire.New(o.id, 1).Uint(3).Int(w).Int(h).Int(60000))
	if o.version >= 2 {
		c.send(wire.New(o.id, 3).Int(s.scale))
	}
	if o.version >= 4 {
		c.send(wire.New(o.id, 4).String("screen"))
	}
	if o.version >= 2 {
		c.send(wire.New(o.id, 2))
	}
}
