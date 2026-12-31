package compositor

import (
	"encoding/binary"
	"image"

	"github.com/adrianliechti/capybara/desktop/wire"
)

type wmBase struct{ version uint32 }

func (b *wmBase) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		c.add(m.Uint(), &positioner{})
	case 2:
		id, s := m.Uint(), get[*surface](c, m.Uint())
		if s == nil {
			return
		}
		if s.role != nil {
			c.fail(m.Object, 0, "surface %d has a role", s.id)
			return
		}
		xs := &xdgSurface{id: id, s: s, version: b.version}
		if c.add(id, xs) {
			s.role = xs
		}
	case 3: // pong
	}
}

// positioner says where a popup goes.
type positioner struct {
	w, h          int
	anchor        image.Rectangle
	edge, gravity uint32
	adjust        uint32
	offset        image.Point
}

func (p *positioner) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		p.w, p.h = int(m.Int()), int(m.Int())
		if p.w <= 0 || p.h <= 0 {
			c.fail(m.Object, 0, "popup of %dx%d", p.w, p.h)
		}
	case 2:
		p.anchor = box(m)
	case 3:
		p.edge = m.Uint()
	case 4:
		p.gravity = m.Uint()
	case 5:
		p.adjust = m.Uint()
	case 6:
		p.offset = image.Pt(int(m.Int()), int(m.Int()))
	}
}

// Sides of an anchor or a gravity as -1, 0 or 1 in both directions.
func sides(e uint32) (x, y int) {
	switch e {
	case 3, 5, 6:
		x = -1
	case 4, 7, 8:
		x = 1
	}
	switch e {
	case 1, 5, 7:
		y = -1
	case 2, 6, 8:
		y = 1
	}
	return
}

// place finds room in an area. All is relative to the parent's geometry.
func (p *positioner) place(area image.Rectangle) image.Rectangle {
	ex, ey := sides(p.edge)
	gx, gy := sides(p.gravity)
	x, w := along(p.anchor.Min.X, p.anchor.Max.X, ex, gx, p.offset.X, p.w, area.Min.X, area.Max.X, p.adjust)
	y, h := along(p.anchor.Min.Y, p.anchor.Max.Y, ey, gy, p.offset.Y, p.h, area.Min.Y, area.Max.Y, p.adjust>>1)
	return image.Rect(x, y, x+w, y+h)
}

// along does it in one direction. adjust is 1 to slide, 4 to flip and 16 to
// resize.
func along(a0, a1, edge, gravity, offset, size, min_, max_ int, adjust uint32) (int, int) {
	at := func(edge, gravity, offset int) int {
		p := (a0 + a1) / 2
		if edge < 0 {
			p = a0
		} else if edge > 0 {
			p = a1
		}
		switch {
		case gravity < 0:
			p -= size
		case gravity == 0:
			p -= size / 2
		}
		return p + offset
	}
	fits := func(p int) bool { return p >= min_ && p+size <= max_ }
	p := at(edge, gravity, offset)
	if fits(p) {
		return p, size
	}
	if adjust&4 != 0 {
		if q := at(-edge, -gravity, -offset); fits(q) {
			return q, size
		}
	}
	if adjust&1 != 0 {
		p = max(min_, min(p, max_-size))
		if fits(p) {
			return p, size
		}
	}
	if adjust&16 != 0 {
		end := min(p+size, max_)
		p = max(p, min_)
		size = max(end-p, 1)
	}
	return p, size
}

// xdgSurface is a surface that is a window or a popup.
type xdgSurface struct {
	id, version uint32
	s           *surface
	window      *window
	popup       *popup

	geometry, next image.Rectangle // what counts as the window
	started        bool            // the first commit was there
	acked          uint32
	popups         []*popup
}

func (x *xdgSurface) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		if x.window != nil || x.popup != nil {
			c.fail(x.id, 6, "xdg_surface with a role")
			return
		}
		x.gone(c)
		c.remove(x.id)
	case 1:
		w := &window{id: m.Uint(), xs: x}
		if x.window != nil || x.popup != nil {
			c.fail(x.id, 2, "xdg_surface with a role")
		} else if c.add(w.id, w) {
			x.window = w
		}
	case 2:
		p := &popup{id: m.Uint(), xs: x, parent: get[*xdgSurface](c, m.Uint())}
		pos := get[*positioner](c, m.Uint())
		if pos == nil || p.parent == nil {
			c.fail(x.id, 3, "popup without a parent")
			return
		}
		if c.add(p.id, p) {
			p.pos = *pos
			x.popup = p
			p.parent.popups = append(p.parent.popups, p)
		}
	case 3:
		x.next = box(m)
	case 4:
		x.acked = m.Uint()
	}
}

func (x *xdgSurface) gone(*client) {
	if x.s.role == role(x) {
		x.s.role = nil
	}
}

func (x *xdgSurface) configure() uint32 {
	serial := x.s.c.server.next()
	x.s.c.send(wire.New(x.id, 0).Uint(serial))
	return serial
}

func (x *xdgSurface) commit(s *surface, next *state) bool {
	if x.window == nil && x.popup == nil {
		s.c.fail(x.id, 1, "xdg_surface without a role")
		return false
	}
	if next.buffer != nil && !x.started {
		s.c.fail(x.id, 3, "a buffer before the first configure")
		return false
	}
	return true
}

func (x *xdgSurface) applied(s *surface) {
	x.geometry = x.next
	if x.geometry.Empty() {
		x.geometry = image.Rect(0, 0, s.w, s.h)
	} else {
		x.geometry = x.geometry.Intersect(image.Rect(-1<<14, -1<<14, 1<<14, 1<<14))
	}
	first := !x.started
	x.started = true
	switch {
	case x.window != nil:
		x.window.applied(first)
	case x.popup != nil:
		x.popup.applied(first)
	}
}

// origin returns where the geometry is on the screen.
func (x *xdgSurface) origin() image.Point {
	if x.window != nil {
		return image.Pt(x.window.x, x.window.y)
	}
	if x.popup != nil && x.popup.parent != nil {
		return x.popup.parent.origin().Add(x.popup.at.Min)
	}
	return image.Point{}
}

type popup struct {
	id     uint32
	xs     *xdgSurface
	parent *xdgSurface
	pos    positioner
	at     image.Rectangle // in the parent's geometry
	open   bool
	over   bool // it was told to go
}

func (p *popup) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		p.gone(c)
		c.remove(p.id)
	case 1:
		t := &c.server.seat
		t.popups = append(t.popups, p)
	case 2:
		if pos := get[*positioner](c, m.Uint()); pos != nil {
			p.pos = *pos
			c.send(wire.New(p.id, 2).Uint(m.Uint()))
			p.configure()
		}
	}
}

func (p *popup) configure() {
	s := p.xs.s.c.server
	area := image.Rect(0, 0, s.w, s.h).Sub(p.parent.origin())
	p.at = p.pos.place(area)
	p.xs.s.c.send(wire.New(p.id, 0).Int(p.at.Min.X).Int(p.at.Min.Y).Int(p.at.Dx()).Int(p.at.Dy()))
	p.xs.configure()
}

func (p *popup) applied(first bool) {
	if first {
		p.configure()
		return
	}
	s := p.xs.s.c.server
	if open := p.xs.s.texture != nil; open != p.open {
		p.open = open
		for _, o := range s.seat.popups {
			if o == p && open {
				s.seat.setFocus(p.xs.s)
			}
		}
		if !open {
			s.refocus()
		}
		s.seat.update()
	}
}

// dismiss tells the program to close it. It is not drawn from now on.
func (p *popup) dismiss() {
	if !p.over {
		p.over = true
		p.xs.s.c.send(wire.New(p.id, 1))
		p.xs.s.c.server.change()
	}
}

func (p *popup) gone(c *client) {
	s := c.server
	if p.parent != nil {
		p.parent.popups = without(p.parent.popups, p)
		p.parent = nil
	}
	s.seat.popups = without(s.seat.popups, p)
	p.xs.popup = nil
	p.xs.started = false
	p.over = true
	s.refocus()
	s.seat.update()
	s.change()
}

// window is a toplevel.
type window struct {
	id    uint32
	xs    *xdgSurface
	title string
	app   string
	group *window // the window that a dialog belongs to

	x, y       int // of the geometry
	mapped     bool
	minimized  bool
	mode       mode
	restore    image.Rectangle // before the mode
	decorated  bool            // it has a frame of the server
	decoration uint32
	minW, minH int
	maxW, maxH int

	w, h     int // last asked for
	resizing bool
	anchorX  int // the right or bottom edge that stays in a resize
	anchorY  int
	edges    uint32
	last     uint32 // serial of the last configure

	frame frame
}

// mode is how a window fills the screen.
type mode int

const (
	modeNormal mode = iota
	modeMaximized
	modeLeft
	modeRight
	modeFull
)

func (w *window) request(c *client, m *wire.Message) {
	s := c.server
	switch m.Op {
	case 0:
		w.gone(c)
		c.remove(w.id)
	case 1:
		w.group = get[*window](c, m.Uint())
	case 2:
		w.title = m.String()
		s.change()
	case 3:
		w.app = m.String()
	case 5:
		if s.seat.grab && s.seat.hover != nil && s.seat.hover.c == c {
			s.startMove(w, 0)
		}
	case 6:
		m.Uint()
		m.Uint()
		if edges := m.Uint(); s.seat.grab && s.seat.hover != nil && s.seat.hover.c == c {
			s.startMove(w, edges)
		}
	case 7:
		w.maxW, w.maxH = int(m.Int()), int(m.Int())
	case 8:
		w.minW, w.minH = int(m.Int()), int(m.Int())
	case 9:
		w.setMode(modeMaximized)
	case 10:
		if w.mode == modeMaximized {
			w.setMode(modeNormal)
		} else {
			w.configure()
		}
	case 11:
		w.setMode(modeFull)
	case 12:
		if w.mode == modeFull {
			w.setMode(modeNormal)
		} else {
			w.configure()
		}
	case 13:
		w.minimize()
	}
}

func (w *window) server() *Server { return w.xs.s.c.server }

// configure asks the program for a size. 0 lets it choose.
func (w *window) configure() {
	if !w.xs.started {
		return
	}
	c := w.xs.s.c
	var states []byte
	add := func(v uint32) { states = binary.NativeEndian.AppendUint32(states, v) }
	switch w.mode {
	case modeMaximized:
		add(1)
	case modeFull:
		add(2)
	case modeLeft, modeRight:
		if w.xs.version >= 2 {
			add(7)
			add(8)
			if w.mode == modeLeft {
				add(5)
			} else {
				add(6)
			}
		}
	}
	if w.resizing {
		add(3)
	}
	if w.server().focused() == w {
		add(4)
	}
	if w.xs.version >= 4 {
		a := w.server().area()
		c.send(wire.New(w.id, 2).Int(a.Dx() - 2*border).Int(a.Dy() - titleHeight - border))
	}
	c.send(wire.New(w.id, 0).Int(w.w).Int(w.h).Array(states))
	w.last = w.xs.configure()
}

func (w *window) close() { w.xs.s.c.send(wire.New(w.id, 1)) }

func (w *window) applied(first bool) {
	s := w.server()
	if first {
		// The last bits of wm_capabilities: maximize, fullscreen, minimize.
		if w.xs.version >= 5 {
			var caps []byte
			for _, v := range []uint32{2, 3, 4} {
				caps = binary.NativeEndian.AppendUint32(caps, v)
			}
			w.xs.s.c.send(wire.New(w.id, 3).Array(caps))
		}
		if w.decoration != 0 {
			w.xs.s.c.send(wire.New(w.decoration, 0).Uint(w.style()))
		}
		w.configure()
		return
	}
	g := w.xs.geometry
	if mapped := w.xs.s.texture != nil; mapped != w.mapped {
		w.mapped = mapped
		if mapped {
			s.open(w)
		} else {
			s.closed_(w)
			w.xs.started = false
		}
		return
	}
	// The program chooses the size in the end, so the edges that do not move
	// are put right when it is there.
	if w.edges&4 != 0 {
		w.x = w.anchorX - g.Dx()
	}
	if w.edges&1 != 0 {
		w.y = w.anchorY - g.Dy()
	}
	if w.edges != 0 && !w.resizing && w.xs.acked == w.last {
		w.edges = 0
	}
}

func (w *window) gone(c *client) {
	if w.mapped {
		w.mapped = false
		c.server.closed_(w)
	}
	w.xs.window, w.xs.started = nil, false
	for o := range c.objects {
		if x, ok := c.objects[o].(*window); ok && x.group == w {
			x.group = nil
		}
	}
	c.server.change()
}

func (w *window) style() uint32 {
	if w.decorated {
		return 2
	}
	return 1
}

type decorationManager struct{}

func (decorationManager) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		id, w := m.Uint(), get[*window](c, m.Uint())
		if w == nil {
			return
		}
		if c.add(id, &decoration{w}) {
			w.decoration, w.decorated = id, true
		}
	}
}

type decoration struct{ w *window }

func (d *decoration) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		d.w.decoration, d.w.decorated = 0, false
		c.remove(m.Object)
		c.server.change()
		return
	case 1, 2:
		// The frame is always the server's.
		d.w.decorated = true
	}
	if d.w.xs.started {
		c.send(wire.New(m.Object, 0).Uint(d.w.style()))
		d.w.configure()
	}
}
