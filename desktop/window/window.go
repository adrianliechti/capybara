package window

import (
	"image"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// Options are the start of a window. Sizes are in units, which are pixels
// unless the desktop has a scale.
type Options struct {
	Title, ID           string
	Width, Height       int
	MinWidth, MinHeight int
	Maximized           bool
}

// Window is a window with a canvas. Its functions are nil or called by Run.
type Window struct {
	// OnDraw draws the picture. The canvas has the last one still, unless the
	// size changed, and OnDraw returns the parts that are new, nil for all.
	OnDraw func(m *canvas.Image) []image.Rectangle
	// OnResize is called before OnDraw when the size or the scale changed.
	OnResize  func()
	OnKey     func(k Key)
	OnPointer func(p Pointer)
	OnFocus   func(focused bool)
	// OnClose tells whether the window may close.
	OnClose func() bool
	// OnFrame is called when the desktop has shown the last picture.
	OnFrame func()

	app                               *App
	surface, xdg, toplevel, decorated uint32

	w, h       int
	configured bool
	resized    bool
	again      bool // to draw
	waiting    bool // for the last picture to show
	focused    bool
	maximized  bool
	buffers    []*buffer
	front      *buffer
	cursor     Cursor
}

// NewWindow opens a window. It shows with the first picture.
func (a *App) NewWindow(o Options) *Window {
	w := &Window{app: a, w: max(o.Width, 1), h: max(o.Height, 1), resized: true, again: true, cursor: Arrow}
	w.surface = a.new(nil)
	a.conn.Send(wire.New(a.compositor, 0).Uint(w.surface))
	w.xdg = a.new(func(m *wire.Message) { // configure
		a.conn.Send(wire.New(w.xdg, 4).Uint(m.Uint()))
		w.configured = true
	})
	a.conn.Send(wire.New(a.base, 2).Uint(w.xdg).Uint(w.surface))
	w.toplevel = a.new(func(m *wire.Message) {
		switch m.Op {
		case 0:
			width, height := int(m.Int()), int(m.Int())
			states := m.Array()
			w.maximized = false
			for i := 0; i+4 <= len(states); i += 4 {
				if v := *(*uint32)(unsafe.Pointer(&states[i])); v == 1 || v == 2 {
					w.maximized = true
				}
			}
			if width > 0 && height > 0 && (width != w.w || height != w.h) {
				w.w, w.h, w.resized = width, height, true
			}
			// The desktop waits for a commit after each configure.
			w.again = true
		case 1:
			if w.OnClose == nil || w.OnClose() {
				w.Close()
			}
		}
	})
	a.conn.Send(wire.New(w.xdg, 1).Uint(w.toplevel))
	if a.decorations != 0 {
		w.decorated = a.new(nil)
		a.conn.Send(wire.New(a.decorations, 1).Uint(w.decorated).Uint(w.toplevel))
		a.conn.Send(wire.New(w.decorated, 1).Uint(2))
	}
	w.SetTitle(o.Title)
	if o.ID != "" {
		a.conn.Send(wire.New(w.toplevel, 3).String(o.ID))
	}
	if o.MinWidth > 0 || o.MinHeight > 0 {
		a.conn.Send(wire.New(w.toplevel, 8).Int(o.MinWidth).Int(o.MinHeight))
	}
	if o.Maximized {
		w.Maximize(true)
	}
	a.conn.Send(wire.New(w.surface, 6))
	a.windows[w.surface] = w
	return w
}

// Size returns the units, and the pixels of each.
func (w *Window) Size() (width, height, scale int) { return w.w, w.h, w.app.scale }

func (w *Window) Focused() bool { return w.focused }

func (w *Window) SetTitle(s string) { w.app.conn.Send(wire.New(w.toplevel, 2).String(s)) }

func (w *Window) Maximized() bool { return w.maximized }

func (w *Window) Maximize(on bool) {
	op := uint16(10)
	if on {
		op = 9
	}
	w.app.conn.Send(wire.New(w.toplevel, op))
}

func (w *Window) Minimize() { w.app.conn.Send(wire.New(w.toplevel, 13)) }

// Redraw asks for OnDraw as soon as the desktop is ready for a picture.
func (w *Window) Redraw() { w.again = true }

// Close removes the window.
func (w *Window) Close() {
	a := w.app
	if a.windows[w.surface] == nil {
		return
	}
	if w.decorated != 0 {
		a.conn.Send(wire.New(w.decorated, 0))
	}
	a.conn.Send(wire.New(w.toplevel, 0))
	a.conn.Send(wire.New(w.xdg, 0))
	a.conn.Send(wire.New(w.surface, 0))
	for _, b := range w.buffers {
		b.destroy(a)
	}
	w.buffers = nil
	delete(a.windows, w.surface)
	if a.keys.focus == w {
		a.keys.focus = nil
	}
	if a.mouse.w == w {
		a.mouse.w = nil
	}
}

// buffer is a picture that the desktop can read.
type buffer struct {
	id    uint32
	data  []byte
	m     *canvas.Image
	busy  bool // the desktop reads it
	stale []image.Rectangle
}

func (a *App) newBuffer(w, h int) (*buffer, error) {
	size := 4 * w * h
	fd, err := unix.MemfdCreate("window", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	if err := unix.Ftruncate(fd, int64(size)); err != nil {
		return nil, err
	}
	unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK)
	data, err := unix.Mmap(fd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		return nil, err
	}
	b := &buffer{data: data, m: &canvas.Image{Pix: unsafe.Slice((*uint32)(unsafe.Pointer(&data[0])), w*h), Stride: w, W: w, H: h}}
	pool := a.new(nil)
	a.conn.Send(wire.New(a.shm, 0).Uint(pool).FD(fd).Int(size))
	b.id = a.new(func(*wire.Message) { b.busy = false })
	const xrgb = 1
	a.conn.Send(wire.New(pool, 0).Uint(b.id).Int(0).Int(w).Int(h).Int(4 * w).Uint(xrgb))
	a.conn.Send(wire.New(pool, 1))
	return b, nil
}

func (b *buffer) destroy(a *App) {
	a.conn.Send(wire.New(b.id, 0))
	unix.Munmap(b.data)
	b.data, b.m = nil, nil
}

// show draws a picture if there is one to draw.
func (w *Window) show() {
	if !w.again || w.waiting || !w.configured {
		return
	}
	a := w.app
	pw, ph := w.w*a.scale, w.h*a.scale
	if w.resized {
		w.resized = false
		for _, b := range w.buffers {
			b.destroy(a)
		}
		w.buffers, w.front = nil, nil
		a.conn.Send(wire.New(w.surface, 8).Int(a.scale))
		if w.OnResize != nil {
			w.OnResize()
		}
	}
	// The last picture, if the desktop is done with it.
	b := w.front
	if b == nil || b.busy {
		b = nil
		for _, o := range w.buffers {
			if !o.busy {
				b = o
			}
		}
	}
	if b == nil {
		if len(w.buffers) == 3 {
			return // a release comes
		}
		var err error
		if b, err = a.newBuffer(pw, ph); err != nil {
			a.fail(err)
			return
		}
		b.stale = []image.Rectangle{b.m.Bounds()}
		w.buffers = append(w.buffers, b)
	}
	w.again = false
	if w.front != nil && w.front != b {
		for _, r := range b.stale {
			b.m.Copy(r.Min, w.front.m, r)
		}
	}
	b.stale = nil
	changed := []image.Rectangle{b.m.Bounds()}
	if w.OnDraw != nil {
		if c := w.OnDraw(b.m); c != nil && w.front != nil {
			changed = c
		}
	}
	w.front, b.busy = b, true
	for _, o := range w.buffers {
		if o != b {
			for _, r := range changed {
				o.stale = render.Add(o.stale, r)
			}
		}
	}
	a.conn.Send(wire.New(w.surface, 1).Uint(b.id).Int(0).Int(0))
	for _, r := range changed {
		if r = r.Intersect(b.m.Bounds()); !r.Empty() {
			a.conn.Send(wire.New(w.surface, 9).Int(r.Min.X).Int(r.Min.Y).Int(r.Dx()).Int(r.Dy()))
		}
	}
	w.waiting = true
	a.conn.Send(wire.New(w.surface, 3).Uint(a.new(func(*wire.Message) {
		w.waiting = false
		if w.OnFrame != nil {
			w.OnFrame()
		}
	})))
	a.conn.Send(wire.New(w.surface, 6))
}
