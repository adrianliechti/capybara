package compositor

import (
	"encoding/binary"
	"math"

	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// seat is the keyboard and the pointer, and what they are used on.
type seat struct {
	s      *Server
	keymap int // a file
	size   int
	state  keymap.State
	down   []uint32 // keys, for the window that gets the focus

	x, y    float64  // the pointer, in units
	hover   *surface // has the pointer
	hx, hy  float64  // where on it
	offX    float64  // from the pointer to the surface
	offY    float64
	buttons map[int]bool
	grab    bool // a surface has the pointer until all buttons are up
	part    part_
	target  *window // whose frame has it

	focus  *surface // has the keyboard
	popups []*popup // that close with a click elsewhere

	cursor  cursor
	drag    *drag
	lastSup bool // Super was pressed alone
}

// part_ is what the pointer is on, beside surfaces.
type part_ int

const (
	partNone part_ = iota
	partClient
	partTitle
	partClose
	partMaximize
	partEdge
	partBar
	partLauncher
)

func (t *seat) init(s *Server) error {
	t.s, t.state, t.buttons = s, keymap.State{Keymap: s.opt.Keymap, Locked: keymap.Num}, map[int]bool{}
	t.x, t.y = float64(s.w)/2, float64(s.h)/2
	text := append([]byte(s.opt.Keymap.Text), 0)
	fd, err := unix.MemfdCreate("keymap", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return err
	}
	for b := text; len(b) > 0; {
		n, err := unix.Write(fd, b)
		if err != nil {
			unix.Close(fd)
			return err
		}
		b = b[n:]
	}
	// All clients have the same file, so none may change it.
	unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	t.keymap, t.size = fd, len(text)
	return nil
}

type wlSeat struct{ version uint32 }

func (o *wlSeat) request(c *client, m *wire.Message) {
	t := &c.server.seat
	switch m.Op {
	case 0:
		p := &pointer{c: c, id: m.Uint(), version: o.version}
		if c.add(p.id, p) {
			c.pointers = append(c.pointers, p)
			if t.hover != nil && t.hover.c == c {
				p.enter(t.s.next(), t.hover, t.hx, t.hy)
				p.frame()
			}
		}
	case 1:
		k := &keyboard{c: c, id: m.Uint(), version: o.version}
		if !c.add(k.id, k) {
			return
		}
		c.keyboards = append(c.keyboards, k)
		c.send(wire.New(k.id, 0).Uint(1).FD(t.keymap).Int(t.size))
		if o.version >= 4 {
			c.send(wire.New(k.id, 5).Int(30).Int(400))
		}
		if t.focus != nil && t.focus.c == c {
			k.enter(t.s.next(), t.focus)
		}
	case 2:
		c.add(m.Uint(), nop{})
	case 3:
		c.remove(m.Object)
	}
}

type pointer struct {
	c           *client
	id, version uint32
}

func (p *pointer) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0: // set_cursor
		m.Uint()
		s := get[*surface](c, m.Uint())
		x, y := int(m.Int()), int(m.Int())
		if t := &c.server.seat; t.hover == nil || t.hover.c != c {
			return
		}
		c.server.seat.cursor.set(s, x, y)
		c.server.change()
	case 1:
		p.gone(c)
		c.remove(p.id)
	}
}

func (p *pointer) gone(c *client) { c.pointers = without(c.pointers, p) }

func without[T comparable](list []T, v T) []T {
	for i, o := range list {
		if o == v {
			return append(list[:i:i], list[i+1:]...)
		}
	}
	return list
}

func (p *pointer) enter(serial uint32, s *surface, x, y float64) {
	p.c.send(wire.New(p.id, 0).Uint(serial).Uint(s.id).Fixed(x).Fixed(y))
}

func (p *pointer) frame() {
	if p.version >= 5 {
		p.c.send(wire.New(p.id, 5))
	}
}

type keyboard struct {
	c           *client
	id, version uint32
}

func (k *keyboard) request(c *client, m *wire.Message) { // release
	k.gone(c)
	c.remove(k.id)
}

func (k *keyboard) gone(c *client) { c.keyboards = without(c.keyboards, k) }

func (k *keyboard) enter(serial uint32, s *surface) {
	var keys []byte
	for _, code := range k.c.server.seat.down {
		keys = binary.NativeEndian.AppendUint32(keys, code)
	}
	k.c.send(wire.New(k.id, 1).Uint(serial).Uint(s.id).Array(keys))
	k.modifiers(serial)
}

func (k *keyboard) modifiers(serial uint32) {
	st := &k.c.server.seat.state
	k.c.send(wire.New(k.id, 4).Uint(serial).Uint(uint32(st.Held)).Uint(0).Uint(uint32(st.Locked)).Uint(0))
}

// setFocus gives the keyboard to a surface, or to none.
func (t *seat) setFocus(s *surface) {
	if t.focus == s {
		return
	}
	serial := t.s.next()
	if old := t.focus; old != nil && !old.destroyed {
		for _, k := range old.c.keyboards {
			k.c.send(wire.New(k.id, 2).Uint(serial).Uint(old.id))
		}
	}
	t.focus = s
	if s == nil {
		return
	}
	t.s.clip.offer(s.c)
	for _, k := range s.c.keyboards {
		k.enter(serial, s)
	}
}

func (t *seat) key(code int, down bool) {
	s := t.s
	changed := t.state.Update(code, down)
	u := uint32(code)
	was := false
	for _, k := range t.down {
		was = was || k == u
	}
	t.down = without(t.down, u)
	if down {
		t.down = append(t.down, u)
	}
	if s.shortcut(code, down, was) {
		// The program did not see it go down, so it does not see it go up.
		if changed {
			t.modifiers()
		}
		return
	}
	if t.focus != nil && (down != was) {
		serial := s.next()
		for _, k := range t.focus.c.keyboards {
			v := 0
			if down {
				v = 1
			}
			k.c.send(wire.New(k.id, 3).Uint(serial).Uint(s.now()).Uint(u).Int(v))
		}
	}
	if changed {
		t.modifiers()
	}
}

func (t *seat) modifiers() {
	if t.focus != nil {
		serial := t.s.next()
		for _, k := range t.focus.c.keyboards {
			k.modifiers(serial)
		}
	}
}

// point says which surface has the pointer now.
func (t *seat) point(s *surface, x, y float64) {
	if t.hover == s {
		if s != nil && (x != t.hx || y != t.hy) {
			t.hx, t.hy = x, y
			for _, p := range s.c.pointers {
				p.c.send(wire.New(p.id, 2).Uint(t.s.now()).Fixed(x).Fixed(y))
				p.frame()
			}
		}
		return
	}
	serial := t.s.next()
	if old := t.hover; old != nil && !old.destroyed {
		for _, p := range old.c.pointers {
			p.c.send(wire.New(p.id, 1).Uint(serial).Uint(old.id))
			p.frame()
		}
	}
	if s == nil || t.hover == nil || t.hover.c != s.c {
		t.cursor.shape(shapeDefault)
	}
	t.hover, t.hx, t.hy = s, x, y
	if s != nil {
		for _, p := range s.c.pointers {
			p.enter(serial, s, x, y)
			p.frame()
		}
	}
}

func (t *seat) move(x, y float64) {
	s := t.s
	t.x, t.y = max(0, min(x, float64(s.w)-0.01)), max(0, min(y, float64(s.h)-0.01))
	if s.moving() || t.drag != nil && t.drag.motion() {
		return
	}
	if t.grab && t.hover != nil {
		t.point(t.hover, t.x-t.offX, t.y-t.offY)
		return
	}
	t.update()
}

// update looks what is under the pointer.
func (t *seat) update() {
	if t.grab {
		return
	}
	s := t.s
	w, part, sf, x, y := s.under(t.x, t.y)
	old, oldPart := t.target, t.part
	t.target, t.part = w, part
	if sf != nil {
		t.offX, t.offY = t.x-x, t.y-y
	}
	t.point(sf, x, y)
	if sf == nil {
		t.cursor.shape(s.partShape(w, part))
	}
	if old != w || oldPart != part || part == partBar || part == partLauncher {
		s.change()
	}
	s.shell.pointed(part)
}

func (t *seat) button(code int, down bool) {
	s := t.s
	if t.buttons[code] == down {
		return
	}
	if down {
		t.buttons[code] = true
	} else {
		delete(t.buttons, code)
	}
	if !down && s.dropMove() {
		t.update()
		return
	}
	if t.drag != nil {
		if !down && len(t.buttons) == 0 {
			t.drag.drop()
			t.grab = false
			t.update()
		}
		return
	}
	if down && len(t.buttons) == 1 {
		t.dismiss()
		t.update()
		if t.part != partLauncher {
			s.shell.close()
		}
		if t.target != nil && t.part != partBar {
			s.raise(t.target)
		}
		t.grab = t.hover != nil
	}
	if t.hover != nil {
		serial := s.next()
		v := 0
		if down {
			v = 1
		}
		for _, p := range t.hover.c.pointers {
			p.c.send(wire.New(p.id, 3).Uint(serial).Uint(s.now()).Int(code).Int(v))
			p.frame()
		}
	} else {
		s.pressed(t.target, t.part, code, down)
	}
	if !down && len(t.buttons) == 0 {
		t.grab = false
		t.update()
	}
}

func (t *seat) scroll(x, y float64) {
	if t.hover == nil {
		return
	}
	const notch = 15 // units, as other compositors have it
	for _, p := range t.hover.c.pointers {
		if p.version >= 5 {
			p.c.send(wire.New(p.id, 6).Uint(0)) // a wheel
		}
		for axis, v := range [2]float64{y, x} {
			if v == 0 {
				continue
			}
			if p.version >= 8 {
				p.c.send(wire.New(p.id, 9).Int(axis).Int(int(math.Round(v * 120))))
			} else if n := int(math.Trunc(v)); p.version >= 5 && n != 0 {
				p.c.send(wire.New(p.id, 8).Int(axis).Int(n))
			}
			p.c.send(wire.New(p.id, 4).Uint(t.s.now()).Int(axis).Fixed(v * notch))
		}
		p.frame()
	}
}

// dismiss closes popups that the pointer is not on.
func (t *seat) dismiss() {
	if len(t.popups) == 0 {
		return
	}
	_, _, sf, _, _ := t.s.under(t.x, t.y)
	if sf != nil && sf.c == t.popups[0].xs.s.c {
		return // the program decides
	}
	for i := len(t.popups) - 1; i >= 0; i-- {
		t.popups[i].dismiss()
	}
	t.popups = nil
}

// forget is for a surface that goes.
func (t *seat) forget(s *surface) {
	if t.hover == s {
		t.hover, t.grab = nil, false
	}
	if t.focus == s {
		t.focus = nil
	}
	if t.cursor.s == s {
		t.cursor.shape(shapeDefault)
	}
	if t.drag != nil {
		t.drag.forget(s)
	}
}
