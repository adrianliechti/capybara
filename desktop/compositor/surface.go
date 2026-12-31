package compositor

import (
	"image"
	"math"

	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/wire"
)

type compositor struct{}

func (compositor) request(c *client, m *wire.Message) {
	id := m.Uint()
	switch m.Op {
	case 0: // create_surface
		s := &surface{c: c, id: id}
		s.pending.scale, s.state.scale = 1, 1
		if c.add(id, s) {
			if m := c.server.scale; m > 1 {
				s.preferScale()
			}
		}
	case 1: // create_region
		c.add(id, &region{})
	}
}

// region is a list of rectangles that are in or not, the last one wins.
type region struct{ parts []part }

type part struct {
	r  image.Rectangle
	in bool
}

func (r *region) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1, 2:
		r.parts = append(r.parts, part{box(m), m.Op == 1})
	}
}

func (r *region) contains(p image.Point) bool {
	in := false
	for _, q := range r.parts {
		if p.In(q.r) {
			in = q.in
		}
	}
	return in
}

// box reads x, y, width and height. Clients like to say 2^31-1.
func box(m *wire.Message) image.Rectangle {
	const far = 1 << 24
	limit := func(v int32) int { return int(max(-far, min(far, v))) }
	x, y, w, h := limit(m.Int()), limit(m.Int()), limit(m.Int()), limit(m.Int())
	return image.Rectangle{Min: image.Pt(x, y), Max: image.Pt(x+max(w, 0), y+max(h, 0))}
}

// state is what a commit changes at once.
type state struct {
	attached  bool
	buffer    *buffer
	shift     image.Point
	damage    []image.Rectangle // in pixels of the buffer
	callbacks []*callback
	input     *region // nil for everywhere
	inputSet  bool
	opaque    *region
	opaqueSet bool
	scale     int
	view      view
}

// view is what wp_viewport sets.
type view struct {
	source        bool
	x, y, w, h    float64
	width, height int // 0 if not set
}

// role is what a surface is used for.
type role interface {
	// commit is called before the state applies and may refuse it.
	commit(s *surface, next *state) bool
	// applied is called afterwards.
	applied(s *surface)
}

type surface struct {
	c         *client
	id        uint32
	pending   state
	cached    *state // of a synchronized subsurface
	state     state
	role      role
	destroyed bool
	viewport  uint32

	texture *render.Texture // nil while it shows nothing
	w, h    int             // in units
	// Subsurfaces below and above, from the bottom to the top.
	below, above []*subsurface
	outputs      bool // it was told where it is
}

func (s *surface) request(c *client, m *wire.Message) {
	p := &s.pending
	switch m.Op {
	case 0: // destroy
		s.gone(c)
		c.remove(s.id)
	case 1: // attach
		b := get[*buffer](c, m.Uint())
		shift := image.Pt(int(m.Int()), int(m.Int()))
		if p.buffer != nil {
			p.buffer.forget()
		}
		if b != nil {
			b.hold()
		}
		p.buffer, p.attached = b, true
		if shift != (image.Point{}) {
			p.shift = shift
		}
	case 2: // damage, in units
		r := box(m)
		k := max(p.scale, 1)
		if p.view.width != 0 || p.view.source {
			r, k = image.Rect(0, 0, 1<<24, 1<<24), 1
		}
		p.damage = render.Add(p.damage, image.Rectangle{Min: r.Min.Mul(k), Max: r.Max.Mul(k)})
	case 3: // frame
		cb := &callback{c, m.Uint()}
		if c.add(cb.id, cb) {
			p.callbacks = append(p.callbacks, cb)
		}
	case 4:
		p.opaque, p.opaqueSet = copyRegion(get[*region](c, m.Uint())), true
	case 5:
		p.input, p.inputSet = copyRegion(get[*region](c, m.Uint())), true
	case 6:
		s.commit()
	case 7: // set_buffer_transform: screens here are never turned
	case 8:
		p.scale = int(m.Int())
		if p.scale <= 0 {
			c.fail(s.id, 0, "scale %d", p.scale)
		}
	case 9:
		p.damage = render.Add(p.damage, box(m))
	case 10:
		p.shift = image.Pt(int(m.Int()), int(m.Int()))
	}
}

func copyRegion(r *region) *region {
	if r == nil {
		return nil
	}
	return &region{append([]part(nil), r.parts...)}
}

func (s *surface) preferScale() {
	if o, ok := s.c.objects[s.id]; ok && o == object(s) {
		s.c.send(wire.New(s.id, 2).Int(s.c.server.scale))
	}
}

// commit takes the pending state, or keeps it until the parent commits.
func (s *surface) commit() {
	next := s.pending
	s.pending = state{scale: next.scale, view: next.view}
	if s.role != nil && !s.role.commit(s, &next) {
		return
	}
	s.apply(&next)
}

// merge puts a newer state over one that waits.
func (st *state) merge(next *state) {
	if next.attached {
		if st.buffer != nil {
			st.buffer.drop()
		}
		st.attached, st.buffer = true, next.buffer
	}
	st.shift = st.shift.Add(next.shift)
	for _, r := range next.damage {
		st.damage = render.Add(st.damage, r)
	}
	st.callbacks = append(st.callbacks, next.callbacks...)
	if next.inputSet {
		st.input, st.inputSet = next.input, true
	}
	if next.opaqueSet {
		st.opaque, st.opaqueSet = next.opaque, true
	}
	st.scale, st.view = next.scale, next.view
}

func (s *surface) apply(next *state) {
	if next.inputSet {
		s.state.input = next.input
	}
	if next.opaqueSet {
		s.state.opaque = next.opaque
	}
	s.state.scale, s.state.view = next.scale, next.view
	if next.attached {
		s.show(next.buffer, next.damage)
	}
	s.measure()
	s.c.server.waiting = append(s.c.server.waiting, next.callbacks...)
	for _, list := range [2][]*subsurface{s.below, s.above} {
		for _, sub := range list {
			sub.parentCommit()
		}
	}
	if s.role != nil {
		s.role.applied(s)
	}
	s.c.server.change()
}

// show copies the new pixels, so the client has its buffer back at once.
func (s *surface) show(b *buffer, damage []image.Rectangle) {
	if b == nil {
		s.texture = nil
		return
	}
	defer b.drop()
	if s.texture == nil || s.texture.Image.W != b.w || s.texture.Image.H != b.h {
		s.texture = render.NewTexture(b.w, b.h)
		damage = []image.Rectangle{s.texture.Image.Bounds()}
	}
	s.texture.Opaque = b.opaque()
	for _, r := range damage {
		if !b.load(s.texture.Image, r) {
			s.c.fail(b.id, 2, "the memory of the buffer is gone")
			return
		}
		s.texture.Changed(r)
	}
}

// measure finds the size in units, and whether a region makes it opaque.
func (s *surface) measure() {
	s.w, s.h = 0, 0
	if s.texture == nil {
		return
	}
	k := max(s.state.scale, 1)
	s.w, s.h = s.texture.Image.W/k, s.texture.Image.H/k
	v := &s.state.view
	if v.source {
		s.w, s.h = int(math.Ceil(v.w)), int(math.Ceil(v.h))
	}
	if v.width != 0 {
		s.w, s.h = v.width, v.height
	}
	if o := s.state.opaque; o != nil && !s.texture.Opaque {
		whole := image.Rect(0, 0, s.w, s.h)
		for _, p := range o.parts {
			if p.in && whole.In(p.r) && len(o.parts) == 1 {
				s.texture.Opaque = true
			}
		}
	}
}

// quad returns how the surface is drawn at a place in pixels.
func (s *surface) quad(at image.Point) render.Quad {
	k := s.c.server.scale
	q := render.Plain(s.texture, at)
	q.At = image.Rect(at.X, at.Y, at.X+s.w*k, at.Y+s.h*k)
	if v := &s.state.view; v.source {
		b := float64(max(s.state.scale, 1))
		q.SX, q.SY, q.SW, q.SH = v.x*b, v.y*b, v.w*b, v.h*b
	}
	return q
}

// draw adds the surface and those in it. x and y are in units.
func (s *surface) draw(quads []render.Quad, x, y int) []render.Quad {
	if s.texture == nil {
		return quads
	}
	s.entered()
	for _, sub := range s.below {
		quads = sub.s.draw(quads, x+sub.x, y+sub.y)
	}
	k := s.c.server.scale
	quads = append(quads, s.quad(image.Pt(x*k, y*k)))
	for _, sub := range s.above {
		quads = sub.s.draw(quads, x+sub.x, y+sub.y)
	}
	return quads
}

// entered tells the client on which screen the surface is.
func (s *surface) entered() {
	if !s.outputs && len(s.c.output) > 0 {
		s.outputs = true
		for _, id := range s.c.output {
			s.c.send(wire.New(s.id, 0).Uint(id))
		}
	}
}

// at finds the surface at a place, which is relative to this one.
func (s *surface) at(x, y float64) (*surface, float64, float64) {
	if s.texture == nil {
		return nil, 0, 0
	}
	for i := len(s.above) - 1; i >= 0; i-- {
		sub := s.above[i]
		if t, tx, ty := sub.s.at(x-float64(sub.x), y-float64(sub.y)); t != nil {
			return t, tx, ty
		}
	}
	p := image.Pt(int(math.Floor(x)), int(math.Floor(y)))
	if p.In(image.Rect(0, 0, s.w, s.h)) && (s.state.input == nil || s.state.input.contains(p)) {
		return s, x, y
	}
	for i := len(s.below) - 1; i >= 0; i-- {
		sub := s.below[i]
		if t, tx, ty := sub.s.at(x-float64(sub.x), y-float64(sub.y)); t != nil {
			return t, tx, ty
		}
	}
	return nil, 0, 0
}

func (s *surface) gone(*client) {
	if s.destroyed {
		return
	}
	s.destroyed = true
	if s.pending.buffer != nil {
		s.pending.buffer.forget()
	}
	if s.cached != nil && s.cached.buffer != nil {
		s.cached.buffer.drop()
	}
	s.pending.buffer, s.cached = nil, nil
	s.texture, s.w, s.h = nil, 0, 0
	if s.role != nil {
		s.role.applied(s)
	}
	s.c.server.seat.forget(s)
	s.c.server.change()
}

type subcompositor struct{}

func (subcompositor) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		id, s, parent := m.Uint(), get[*surface](c, m.Uint()), get[*surface](c, m.Uint())
		if s == nil || parent == nil {
			return
		}
		if s.role != nil || s == parent {
			c.fail(m.Object, 0, "surface %d has a role", s.id)
			return
		}
		sub := &subsurface{id: id, s: s, parent: parent, sync: true}
		if c.add(id, sub) {
			s.role = sub
			parent.above = append(parent.above, sub)
		}
	}
}

// subsurface is a part of another surface.
type subsurface struct {
	id        uint32
	s, parent *surface
	x, y      int
	nx, ny    int
	moved     bool
	sync      bool
}

// synced tells whether commits wait for the parent.
func (b *subsurface) synced() bool {
	for b != nil {
		if b.sync {
			return true
		}
		b, _ = b.parent.role.(*subsurface)
	}
	return false
}

func (b *subsurface) commit(s *surface, next *state) bool {
	if !b.synced() {
		if s.cached != nil {
			s.cached.merge(next)
			*next, s.cached = *s.cached, nil
		}
		return true
	}
	if s.cached == nil {
		s.cached = next
	} else {
		s.cached.merge(next)
	}
	return false
}

func (b *subsurface) applied(*surface) {}

func (b *subsurface) parentCommit() {
	if b.moved {
		b.x, b.y, b.moved = b.nx, b.ny, false
	}
	if b.s.cached != nil {
		next := b.s.cached
		b.s.cached = nil
		b.s.apply(next)
	}
}

func (b *subsurface) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		b.gone(c)
		c.remove(b.id)
	case 1:
		b.nx, b.ny, b.moved = int(m.Int()), int(m.Int()), true
	case 2, 3:
		b.restack(get[*surface](c, m.Uint()), m.Op == 2)
	case 4:
		b.sync = true
	case 5:
		b.sync = false
		if !b.synced() {
			b.parentCommit()
		}
	}
}

func (b *subsurface) detach() {
	drop := func(list []*subsurface) []*subsurface {
		for i, o := range list {
			if o == b {
				return append(list[:i:i], list[i+1:]...)
			}
		}
		return list
	}
	b.parent.below, b.parent.above = drop(b.parent.below), drop(b.parent.above)
}

func (b *subsurface) restack(next *surface, above bool) {
	if next == nil {
		return
	}
	b.detach()
	p := b.parent
	if next == p {
		if above {
			p.above = append([]*subsurface{b}, p.above...)
		} else {
			p.below = append(p.below, b)
		}
		return
	}
	for _, list := range []*[]*subsurface{&p.below, &p.above} {
		for i, o := range *list {
			if o.s == next {
				if above {
					i++
				}
				*list = append((*list)[:i:i], append([]*subsurface{b}, (*list)[i:]...)...)
				return
			}
		}
	}
	p.above = append(p.above, b)
}

func (b *subsurface) gone(c *client) {
	b.detach()
	if b.s.role == role(b) {
		b.s.role = nil
	}
	c.server.change()
}

type viewporter struct{}

func (viewporter) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		id, s := m.Uint(), get[*surface](c, m.Uint())
		if s == nil {
			return
		}
		if s.viewport != 0 {
			c.fail(m.Object, 0, "surface %d has a viewport", s.id)
			return
		}
		if c.add(id, &viewport{s}) {
			s.viewport = id
		}
	}
}

type viewport struct{ s *surface }

func (v *viewport) request(c *client, m *wire.Message) {
	p := &v.s.pending.view
	switch m.Op {
	case 0:
		*p = view{}
		v.s.viewport = 0
		c.remove(m.Object)
	case 1:
		p.x, p.y, p.w, p.h = m.Fixed(), m.Fixed(), m.Fixed(), m.Fixed()
		p.source = p.w > 0 && p.h > 0
	case 2:
		p.width, p.height = int(m.Int()), int(m.Int())
		if p.width <= 0 || p.height <= 0 {
			p.width, p.height = 0, 0
		}
	}
}
