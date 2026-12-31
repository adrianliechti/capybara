package compositor

import (
	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// clipboard is what was copied last.
type clipboard struct{ source *dataSource }

// offer tells a client what it could paste.
func (b *clipboard) offer(c *client) {
	for _, d := range c.devices {
		d.selection(b.source)
	}
}

type dataManager struct{ version uint32 }

func (o dataManager) request(c *client, m *wire.Message) {
	id := m.Uint()
	switch m.Op {
	case 0:
		c.add(id, &dataSource{c: c, id: id, version: o.version})
	case 1:
		d := &dataDevice{c: c, id: id, version: o.version}
		if c.add(id, d) {
			c.devices = append(c.devices, d)
			if f := c.server.seat.focus; f != nil && f.c == c {
				d.selection(c.server.clip.source)
			}
		}
	}
}

// dataSource is something that a client has to give.
type dataSource struct {
	c           *client
	id, version uint32
	types       []string
	actions     uint32
	dead        bool
}

func (d *dataSource) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		if len(d.types) < 256 {
			d.types = append(d.types, m.String())
		}
	case 1:
		d.gone(c)
		c.remove(d.id)
	case 2:
		d.actions = m.Uint()
	}
}

func (d *dataSource) gone(c *client) {
	d.dead = true
	s := c.server
	if s.clip.source == d {
		s.clip.source = nil
		if f := s.seat.focus; f != nil {
			s.clip.offer(f.c)
		}
	}
	if s.seat.drag != nil && s.seat.drag.source == d {
		s.seat.drag.end()
	}
}

func (d *dataSource) cancel() {
	if !d.dead {
		d.c.send(wire.New(d.id, 2))
	}
}

// dataOffer is a source at the client that may take it.
type dataOffer struct {
	source  *dataSource
	version uint32
	drag    bool
	taken   bool
	action  uint32
}

func (o *dataOffer) request(c *client, m *wire.Message) {
	d := o.source
	switch m.Op {
	case 0: // accept
		m.Uint()
		kind := m.String()
		o.taken = kind != ""
		if !d.dead {
			b := wire.New(d.id, 0)
			if kind == "" {
				b.Uint(0)
			} else {
				b.String(kind)
			}
			d.c.send(b)
		}
	case 1: // receive
		kind, fd := m.String(), m.FD()
		if fd >= 0 {
			if !d.dead {
				d.c.send(wire.New(d.id, 1).String(kind).FD(fd))
			}
			unix.Close(fd)
		}
	case 2:
		c.remove(m.Object)
	case 3: // finish
		if o.drag && !d.dead && d.version >= 3 {
			d.c.send(wire.New(d.id, 4))
		}
	case 4: // set_actions
		all, best := m.Uint()&d.actions, m.Uint()
		o.action = 0
		if all&best != 0 {
			o.action = best
		} else if all&1 != 0 {
			o.action = 1
		} else if all&2 != 0 {
			o.action = 2
		}
		if o.version >= 3 {
			c.send(wire.New(m.Object, 2).Uint(o.action))
		}
		if !d.dead && d.version >= 3 {
			d.c.send(wire.New(d.id, 5).Uint(o.action))
		}
	}
}

type dataDevice struct {
	c           *client
	id, version uint32
}

func (d *dataDevice) request(c *client, m *wire.Message) {
	s := c.server
	switch m.Op {
	case 0: // start_drag
		source, _, icon := get[*dataSource](c, m.Uint()), get[*surface](c, m.Uint()), get[*surface](c, m.Uint())
		if !s.seat.grab || s.seat.hover == nil || s.seat.hover.c != c || s.seat.drag != nil {
			if source != nil {
				source.cancel()
			}
			return
		}
		g := &drag{s: s, source: source, from: c, icon: icon}
		s.seat.drag = g
		s.seat.point(nil, 0, 0)
		g.motion()
	case 1: // set_selection
		if f := s.seat.focus; f == nil || f.c != c {
			return
		}
		source := get[*dataSource](c, m.Uint())
		if old := s.clip.source; old != nil && old != source {
			old.cancel()
		}
		s.clip.source = source
		s.clip.offer(c)
	case 2:
		d.gone(c)
		c.remove(d.id)
	}
}

func (d *dataDevice) gone(c *client) { c.devices = without(c.devices, d) }

func (d *dataDevice) offer(source *dataSource, drag bool) (uint32, *dataOffer) {
	o := &dataOffer{source: source, version: d.version, drag: drag}
	id := d.c.create(o)
	d.c.send(wire.New(d.id, 0).Uint(id))
	for _, t := range source.types {
		d.c.send(wire.New(id, 0).String(t))
	}
	return id, o
}

func (d *dataDevice) selection(source *dataSource) {
	id := uint32(0)
	if source != nil && !source.dead {
		id, _ = d.offer(source, false)
	}
	d.c.send(wire.New(d.id, 5).Uint(id))
}

// drag carries something from one window to another.
type drag struct {
	s      *Server
	source *dataSource // nil for something inside one client
	from   *client
	icon   *surface
	over   *surface
	offers []*dataOffer
}

func (g *drag) motion() bool {
	s := g.s
	_, _, sf, x, y := s.under(s.seat.x, s.seat.y)
	if sf != nil && g.source == nil && sf.c != g.from {
		sf = nil
	}
	if sf != g.over {
		g.leave()
		g.over = sf
		if sf != nil {
			serial := s.next()
			for _, d := range sf.c.devices {
				id := uint32(0)
				if g.source != nil {
					var o *dataOffer
					id, o = d.offer(g.source, true)
					g.offers = append(g.offers, o)
					if d.version >= 3 {
						d.c.send(wire.New(id, 1).Uint(g.source.actions))
					}
				}
				d.c.send(wire.New(d.id, 1).Uint(serial).Uint(sf.id).Fixed(x).Fixed(y).Uint(id))
			}
		}
	} else if sf != nil {
		for _, d := range sf.c.devices {
			d.c.send(wire.New(d.id, 3).Uint(s.now()).Fixed(x).Fixed(y))
		}
	}
	s.change()
	return true
}

func (g *drag) leave() {
	if g.over != nil && !g.over.destroyed {
		for _, d := range g.over.c.devices {
			d.c.send(wire.New(d.id, 2))
		}
	}
	g.over, g.offers = nil, nil
}

func (g *drag) drop() {
	taken := false
	for _, o := range g.offers {
		taken = taken || o.taken && (o.version < 3 || o.action != 0)
	}
	if g.over != nil && (taken || g.source == nil) {
		for _, d := range g.over.c.devices {
			d.c.send(wire.New(d.id, 4))
		}
		if g.source != nil && !g.source.dead && g.source.version >= 3 {
			g.source.c.send(wire.New(g.source.id, 3))
		}
		g.over = nil // it keeps the offer
	} else if g.source != nil {
		g.source.cancel()
	}
	g.end()
}

func (g *drag) end() {
	g.leave()
	g.s.seat.drag = nil
	g.s.change()
}

func (g *drag) forget(s *surface) {
	if g.icon == s {
		g.icon = nil
	}
	if g.over == s {
		g.over, g.offers = nil, nil
	}
}

func (g *drag) draw(q []render.Quad) []render.Quad {
	if g.icon == nil {
		return q
	}
	return g.icon.draw(q, int(g.s.seat.x), int(g.s.seat.y))
}
