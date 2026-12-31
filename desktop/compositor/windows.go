package compositor

import (
	"image"

	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/render"
)

// Sizes in units.
const (
	barHeight   = 28
	titleHeight = 28
	border      = 1
	grip        = 6 // outside a frame, to resize it
)

// area is the screen without the bar.
func (s *Server) area() image.Rectangle { return image.Rect(0, barHeight, s.w, s.h) }

// insets is how much the frame adds to a window.
func (w *window) insets() (top, side int) {
	if !w.decorated || w.mode == modeFull || w.mode == modeMaximized {
		return 0, 0 // the bar has the title of a maximized window
	}
	return titleHeight + border, border
}

// outer is the window with its frame.
func (w *window) outer() image.Rectangle {
	top, side := w.insets()
	g := w.xs.geometry
	return image.Rect(w.x-side, w.y-top, w.x+g.Dx()+side, w.y+g.Dy()+side)
}

// fit sets place and size of a window that fills an outer rectangle.
func (w *window) fit(r image.Rectangle) {
	top, side := w.insets()
	w.x, w.y = r.Min.X+side, r.Min.Y+top
	w.w, w.h = max(r.Dx()-2*side, 1), max(r.Dy()-top-side, 1)
}

func (w *window) setMode(m mode) {
	s := w.server()
	if m == w.mode {
		w.configure()
		return
	}
	if w.mode == modeNormal && w.mapped {
		g := w.xs.geometry
		w.restore = image.Rect(w.x, w.y, w.x+g.Dx(), w.y+g.Dy())
	}
	w.mode = m
	w.edges = 0
	if m == modeNormal {
		r := w.restore
		if r.Empty() {
			w.w, w.h = 0, 0
			top, side := w.insets()
			w.x, w.y = side+40, barHeight+top+40
		} else {
			w.x, w.y, w.w, w.h = r.Min.X, r.Min.Y, r.Dx(), r.Dy()
		}
	} else {
		w.fill()
	}
	w.configure()
	s.change()
}

// fill puts a window where its mode wants it.
func (w *window) fill() {
	s := w.server()
	a := s.area()
	switch w.mode {
	case modeFull:
		a = image.Rect(0, 0, s.w, s.h)
	case modeLeft:
		a.Max.X = s.w / 2
	case modeRight:
		a.Min.X = s.w / 2
	case modeNormal:
		return
	}
	w.fit(a)
}

func (w *window) minimize() {
	s := w.server()
	w.minimized = true
	s.windows = append([]*window{w}, without(s.windows, w)...)
	s.refocus()
	s.change()
}

// open shows a new window.
func (s *Server) open(w *window) {
	s.windows = append(s.windows, w)
	if w.mode != modeNormal {
		w.fill()
	} else {
		g := w.xs.geometry
		top, side := w.insets()
		size := image.Pt(g.Dx()+2*side, g.Dy()+top+side)
		in := s.area()
		if p := w.group; p != nil && p.mapped {
			in = p.outer()
		}
		at := in.Min.Add(in.Max).Sub(size).Div(2)
		// Not exactly over another one.
		for moved := true; moved; {
			moved = false
			for _, o := range s.windows {
				if o != w && o.mapped && o.outer().Min == at {
					at, moved = at.Add(image.Pt(titleHeight, titleHeight)), true
				}
			}
		}
		at.X = max(0, min(at.X, s.w-size.X))
		at.Y = max(barHeight, min(at.Y, s.h-size.Y))
		w.x, w.y = at.X+side, at.Y+top
		w.w, w.h = g.Dx(), g.Dy()
	}
	s.shell.close()
	s.raise(w)
	s.seat.update()
}

func (s *Server) closed_(w *window) {
	if s.shell.move.w == w {
		s.shell.move.w = nil
	}
	s.windows = without(s.windows, w)
	if s.seat.target == w {
		s.seat.target, s.seat.part = nil, partNone
	}
	s.refocus()
	s.seat.update()
	s.change()
}

// focused is the window that is used.
func (s *Server) focused() *window {
	for i := len(s.windows) - 1; i >= 0; i-- {
		if !s.windows[i].minimized {
			return s.windows[i]
		}
	}
	return nil
}

func (s *Server) raise(w *window) {
	old := s.focused()
	w.minimized = false
	s.windows = append(without(s.windows, w), w)
	// Dialogs stay above.
	for _, o := range append([]*window(nil), s.windows...) {
		if o.group == w && !o.minimized {
			s.windows = append(without(s.windows, o), o)
		}
	}
	if now := s.focused(); now != old {
		if old != nil && old.mapped {
			old.configure()
		}
		now.configure()
	}
	s.refocus()
	s.change()
}

// refocus gives the keyboard to where it belongs.
func (s *Server) refocus() {
	if s.shell.open {
		s.seat.setFocus(nil)
		return
	}
	if n := len(s.seat.popups); n > 0 && !s.seat.popups[n-1].over && s.seat.popups[n-1].open {
		s.seat.setFocus(s.seat.popups[n-1].xs.s)
		return
	}
	w := s.focused()
	if w == nil {
		s.seat.setFocus(nil)
		return
	}
	if s.seat.focus != w.xs.s {
		s.seat.setFocus(w.xs.s)
		w.configure()
	}
}

// arrange puts everything on a screen of another size.
func (s *Server) arrange() {
	for c := range s.clients {
		for _, id := range c.output {
			if o, ok := c.objects[id].(*wlOutput); ok {
				o.describe(c)
			}
		}
	}
	for _, w := range s.windows {
		if w.mode != modeNormal {
			w.fill()
			w.configure()
			continue
		}
		o := w.outer()
		w.x += max(0, min(o.Min.X, s.w-o.Dx())) - o.Min.X
		w.y += max(barHeight, min(o.Min.Y, s.h-o.Dy())) - o.Min.Y
	}
	s.seat.move(s.seat.x, s.seat.y)
}

// under finds what is at a place of the screen.
func (s *Server) under(x, y float64) (*window, part_, *surface, float64, float64) {
	p := image.Pt(int(x), int(y))
	if s.shell.open && p.In(s.shell.box()) {
		return nil, partLauncher, nil, 0, 0
	}
	full := s.focused()
	if (full == nil || full.mode != modeFull) && p.Y < barHeight {
		return nil, partBar, nil, 0, 0
	}
	for i := len(s.windows) - 1; i >= 0; i-- {
		w := s.windows[i]
		if w.minimized {
			continue
		}
		if sf, sx, sy := w.xs.popupAt(x, y); sf != nil {
			return w, partClient, sf, sx, sy
		}
		o := w.xs.origin().Sub(w.xs.geometry.Min)
		if sf, sx, sy := w.xs.s.at(x-float64(o.X), y-float64(o.Y)); sf != nil {
			return w, partClient, sf, sx, sy
		}
		if top, _ := w.insets(); top == 0 {
			continue
		}
		r := w.outer()
		if !p.In(r.Inset(-grip)) {
			continue
		}
		if !p.In(r) || p.Y >= w.y || p.X == r.Min.X || p.X == r.Max.X-1 || p.Y == r.Min.Y {
			return w, partEdge, nil, 0, 0
		}
		if p.X >= r.Max.X-titleHeight {
			return w, partClose, nil, 0, 0
		}
		return w, partTitle, nil, 0, 0
	}
	return nil, partNone, nil, 0, 0
}

func (x *xdgSurface) popupAt(px, py float64) (*surface, float64, float64) {
	for i := len(x.popups) - 1; i >= 0; i-- {
		p := x.popups[i]
		if p.over || !p.open {
			continue
		}
		if sf, sx, sy := p.xs.popupAt(px, py); sf != nil {
			return sf, sx, sy
		}
		o := p.xs.origin().Sub(p.xs.geometry.Min)
		if sf, sx, sy := p.xs.s.at(px-float64(o.X), py-float64(o.Y)); sf != nil {
			return sf, sx, sy
		}
	}
	return nil, 0, 0
}

// edges returns which sides of a window the pointer is at, as in xdg_toplevel.
func (s *Server) edges(w *window) uint32 {
	const corner = 16
	r := w.outer()
	x, y := int(s.seat.x), int(s.seat.y)
	var e uint32
	if y < r.Min.Y+1 || y < r.Min.Y+corner && (x < r.Min.X+1 || x >= r.Max.X-1) {
		e |= 1
	} else if y >= r.Max.Y-1 || y >= r.Max.Y-corner && (x < r.Min.X+1 || x >= r.Max.X-1) {
		e |= 2
	}
	if x < r.Min.X+1 || x < r.Min.X+corner && e != 0 {
		e |= 4
	} else if x >= r.Max.X-1 || x >= r.Max.X-corner && e != 0 {
		e |= 8
	}
	return e
}

func (s *Server) partShape(w *window, p part_) uint32 {
	switch p {
	case partEdge:
		switch s.edges(w) {
		case 1, 2:
			return shapeNS
		case 4, 8:
			return shapeEW
		case 5, 10:
			return shapeNWSE
		case 6, 9:
			return shapeNESW
		}
	case partLauncher:
		if s.shell.search().Contains(int(s.seat.x), int(s.seat.y)) {
			return shapeText
		}
	}
	return shapeDefault
}

// move is a window that follows the pointer.
type move struct {
	w      *window
	edges  uint32 // 0 to move it
	x, y   float64
	from   image.Rectangle
	begun  bool
	target mode // where a drop puts it
}

func (s *Server) startMove(w *window, edges uint32) {
	if w.mode == modeFull {
		return
	}
	g := w.xs.geometry
	s.shell.move = move{w: w, edges: edges, x: s.seat.x, y: s.seat.y, from: image.Rect(w.x, w.y, w.x+g.Dx(), w.y+g.Dy())}
	if edges != 0 {
		w.mode, w.resizing, w.edges = modeNormal, true, edges
		w.anchorX, w.anchorY = s.shell.move.from.Max.X, s.shell.move.from.Max.Y
	}
	s.seat.point(nil, 0, 0)
	if edges == 0 {
		s.seat.cursor.shape(shapeDefault)
	}
}

// moving handles a motion of the pointer while a window follows it.
func (s *Server) moving() bool {
	m := &s.shell.move
	w := m.w
	if w == nil {
		return false
	}
	dx, dy := int(s.seat.x-m.x), int(s.seat.y-m.y)
	if !m.begun && dx*dx+dy*dy < 9 {
		return true
	}
	m.begun = true
	s.change()
	if m.edges == 0 {
		if w.mode != modeNormal {
			// It comes loose, under the pointer.
			r := w.restore
			old := w.xs.geometry
			w.setMode(modeNormal)
			width := r.Dx()
			if width == 0 {
				width = old.Dx()
			}
			top, _ := w.insets()
			m.from.Min = image.Pt(int(m.x)-width*(int(m.x)-m.from.Min.X)/max(old.Dx(), 1), int(m.y)+top/2)
		}
		w.x, w.y = m.from.Min.X+dx, m.from.Min.Y+dy
		top, _ := w.insets()
		w.y = max(w.y, barHeight+top)
		m.target = modeNormal
		switch {
		case s.seat.x < 2:
			m.target = modeLeft
		case s.seat.x >= float64(s.w)-2:
			m.target = modeRight
		case s.seat.y < barHeight/2:
			m.target = modeMaximized
		}
		return true
	}
	r := m.from
	minW, minH := max(w.minW, 120), max(w.minH, 60)
	if m.edges&4 != 0 {
		r.Min.X = min(r.Min.X+dx, r.Max.X-minW)
	} else if m.edges&8 != 0 {
		r.Max.X = max(r.Max.X+dx, r.Min.X+minW)
	}
	if m.edges&1 != 0 {
		top, _ := w.insets()
		r.Min.Y = max(barHeight+top, min(r.Min.Y+dy, r.Max.Y-minH))
	} else if m.edges&2 != 0 {
		r.Max.Y = max(r.Max.Y+dy, r.Min.Y+minH)
	}
	width, height := r.Dx(), r.Dy()
	if w.maxW > 0 {
		width = min(width, w.maxW)
	}
	if w.maxH > 0 {
		height = min(height, w.maxH)
	}
	if width != w.w || height != w.h {
		w.w, w.h = width, height
		// The program is asked again when it has done the last size.
		if w.xs.acked == w.last {
			w.configure()
		}
	}
	return true
}

func (s *Server) dropMove() bool {
	m := s.shell.move
	if m.w == nil {
		return false
	}
	s.shell.move = move{}
	s.seat.grab = false
	if m.edges != 0 {
		m.w.resizing = false
		m.w.configure()
	} else if m.target != modeNormal {
		m.w.setMode(m.target)
	}
	s.change()
	return true
}

// pressed is a button on a part of the desktop itself.
func (s *Server) pressed(w *window, p part_, code int, down bool) {
	t := &s.seat
	switch p {
	case partBar:
		s.shell.barPressed(code, down)
	case partLauncher:
		if down && code == keymap.ButtonLeft {
			s.shell.click()
		}
	case partTitle:
		if code != keymap.ButtonLeft || !down {
			return
		}
		if s.shell.double(w) {
			if w.mode == modeMaximized {
				w.setMode(modeNormal)
			} else {
				w.setMode(modeMaximized)
			}
			return
		}
		s.startMove(w, 0)
	case partClose:
		if code == keymap.ButtonLeft && !down {
			w.close()
		}
	case partEdge:
		if code == keymap.ButtonLeft && down {
			e := s.edges(w)
			s.startMove(w, e)
			t.cursor.shape(s.partShape(w, p))
		}
	case partNone:
		if down && code == keymap.ButtonRight {
			s.shell.show()
		}
	}
	s.change()
}

// shortcut handles keys that are for the desktop.
func (s *Server) shortcut(code int, down, was bool) bool {
	t := &s.seat
	mods := t.state.Held
	super := code == keymap.KeyLeftMeta || code == keymap.KeyRightMeta
	if super {
		if down {
			t.lastSup = true
		} else if t.lastSup {
			t.lastSup = false
			s.shell.toggle()
		}
		return true
	}
	if down {
		t.lastSup = false
	}
	if !down {
		return s.shell.open
	}
	w := s.focused()
	switch {
	case code == keymap.KeySpace && mods&(keymap.Alt|keymap.Super) != 0 && mods&keymap.Ctrl == 0:
		s.shell.toggle()
	case code == keymap.KeyTab && mods&(keymap.Alt|keymap.Super) != 0:
		s.cycle(mods&keymap.Shift != 0)
	case s.shell.open:
		s.shell.key(code, t.state.Mods())
	case w == nil:
		return false
	case mods&keymap.Super != 0 && code == keymap.KeyQ, mods&keymap.Alt != 0 && code == keymap.KeyF4:
		w.close()
	case mods&keymap.Super != 0 && code == keymap.KeyUp:
		w.setMode(modeMaximized)
	case mods&keymap.Super != 0 && code == keymap.KeyDown:
		if w.mode == modeNormal {
			w.minimize()
		} else {
			w.setMode(modeNormal)
		}
	case mods&keymap.Super != 0 && code == keymap.KeyLeft:
		w.setMode(modeLeft)
	case mods&keymap.Super != 0 && code == keymap.KeyRight:
		w.setMode(modeRight)
	default:
		return false
	}
	s.change()
	return true
}

// cycle goes to the window that was used least, or back.
func (s *Server) cycle(back bool) {
	if len(s.windows) < 2 {
		if len(s.windows) == 1 {
			s.raise(s.windows[0])
		}
		return
	}
	s.shell.close()
	if back {
		top := s.windows[len(s.windows)-1]
		s.windows = append([]*window{top}, s.windows[:len(s.windows)-1]...)
		s.raise(s.windows[len(s.windows)-1])
		return
	}
	s.raise(s.windows[0])
}

// scene lists all that is on the screen.
func (s *Server) scene(q []render.Quad) []render.Quad {
	k := s.scale
	q = append(q, render.Quad{Color: colorBack, At: image.Rect(0, 0, (s.w+1)*k, (s.h+1)*k)})
	full := s.focused()
	bar := full == nil || full.mode != modeFull
	active := full
	if s.shell.open {
		active = nil
	}
	for _, w := range s.windows {
		if w.minimized {
			continue
		}
		if w == full && bar {
			q = s.shell.drop(q)
		}
		q = w.frame.draw(w, w == active, q)
		q = w.xs.draw(q)
	}
	if bar {
		q = s.shell.drawBar(q)
	}
	if s.shell.open {
		q = s.shell.drawLauncher(q)
	}
	if s.seat.drag != nil {
		q = s.seat.drag.draw(q)
	}
	return s.seat.cursor.draw(s, q)
}

// draw adds the surface and the popups that belong to it.
func (x *xdgSurface) draw(q []render.Quad) []render.Quad {
	o := x.origin().Sub(x.geometry.Min)
	q = x.s.draw(q, o.X, o.Y)
	for _, p := range x.popups {
		if p.open && !p.over {
			q = p.xs.draw(q)
		}
	}
	return q
}
