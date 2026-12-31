package window

import (
	"time"

	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// Mods are the keys held with another one.
type Mods uint8

const (
	Shift Mods = 1 << iota
	Alt
	Ctrl
	Super
	AltGr
	CapsLock
	NumLock
)

// Key is a key that goes down or up. Name and Code are the key and code of
// the web's KeyboardEvent.
type Key struct {
	Name      string // "a", "Enter", "ArrowUp", "Dead"
	Code      string // "KeyA"
	Text      string // what it writes, with a dead key before it
	Unshifted rune   // the character without modifiers, or 0
	Mods      Mods
	Down      bool
	Repeat    bool
}

func (a *App) mods() Mods {
	var m Mods
	for _, p := range [...]struct {
		x keymap.Mods
		m Mods
	}{{keymap.Shift, Shift}, {keymap.Alt, Alt}, {keymap.Ctrl, Ctrl}, {keymap.Super, Super}, {keymap.AltGr, AltGr}, {keymap.Caps, CapsLock}, {keymap.Num, NumLock}} {
		if a.keys.mods&p.x != 0 {
			m |= p.m
		}
	}
	return m
}

func (a *App) keyEvent(m *wire.Message) {
	k := &a.keys
	switch m.Op {
	case 0: // keymap
		kind, fd, size := m.Uint(), m.FD(), int(m.Uint())
		if fd < 0 {
			return
		}
		defer unix.Close(fd)
		if kind != 1 || size <= 0 {
			return
		}
		data, err := unix.Mmap(fd, 0, size, unix.PROT_READ, unix.MAP_PRIVATE)
		if err != nil {
			a.fail(err)
			return
		}
		text := string(data[:size-1])
		unix.Munmap(data)
		if k.state.Keymap, err = keymap.Parse(text); err != nil {
			a.fail(err)
		}
	case 1: // enter
		a.serial = m.Uint()
		k.focus = a.windows[m.Uint()]
		a.focus(k.focus, true)
	case 2: // leave
		old := k.focus
		k.focus, k.again, k.dead = nil, 0, 0
		a.focus(old, false)
	case 3: // key
		a.serial = m.Uint()
		m.Uint()
		code, down := int(m.Uint()), m.Uint() != 0
		if down {
			if mod, _ := k.state.Keymap.Modifier(code); mod == 0 && k.rate > 0 {
				k.again, k.next = code, time.Now().Add(k.delay)
			}
		} else if k.again == code {
			k.again = 0
		}
		a.press(code, down, false)
	case 4: // modifiers
		m.Uint()
		k.mods = keymap.Mods(m.Uint() | m.Uint() | m.Uint())
	case 5: // repeat_info
		if rate := m.Int(); rate > 0 {
			k.rate = time.Second / time.Duration(rate)
		} else {
			k.rate = 0
		}
		k.delay = time.Duration(m.Int()) * time.Millisecond
	}
}

func (a *App) focus(w *Window, on bool) {
	if w != nil && w.focused != on {
		w.focused = on
		if w.OnFocus != nil {
			w.OnFocus(on)
		}
	}
}

func (a *App) repeat() {
	k := &a.keys
	if !k.repeating() || time.Now().Before(k.next) {
		return
	}
	k.next = k.next.Add(k.rate)
	if now := time.Now(); k.next.Before(now) {
		k.next = now.Add(k.rate)
	}
	a.press(k.again, true, true)
}

func (a *App) press(code int, down, repeat bool) {
	k := &a.keys
	w := k.focus
	if w == nil || k.state.Keymap == nil {
		return
	}
	km := k.state.Keymap
	sym := km.Sym(code, k.mods)
	e := Key{Name: sym.Name(), Code: keymap.Code(code), Mods: a.mods(), Down: down, Repeat: repeat, Unshifted: km.Sym(code, k.mods&keymap.Num).Rune()}
	if down {
		if dead := sym.Dead(); dead != 0 {
			k.dead = dead
		} else if r := sym.Rune(); r != 0 && k.mods&(keymap.Ctrl|keymap.Alt|keymap.Super) == 0 {
			e.Text = string(r)
			if k.dead != 0 {
				e.Text, k.dead = keymap.Compose(k.dead, r), 0
			}
		} else if mod, _ := km.Modifier(code); mod == 0 {
			k.dead = 0
		}
	}
	if w.OnKey != nil {
		w.OnKey(e)
	}
}

// Kind is what a pointer did.
type Kind int

const (
	Move Kind = iota
	Press
	Release
	Scroll
	Leave
)

// Mouse buttons.
const (
	Left   = keymap.ButtonLeft
	Right  = keymap.ButtonRight
	Middle = keymap.ButtonMiddle
)

// Pointer is something the pointer did, at a place in units.
type Pointer struct {
	Kind   Kind
	X, Y   float64
	Button int
	Clicks int  // 2 for a double click
	Held   bool // a button is down
	Mods   Mods
	// ScrollX and ScrollY are units, a notch of a wheel has Lines of 3.
	ScrollX, ScrollY float64
}

type mouse struct {
	w       *Window
	x, y    float64
	enter   uint32
	buttons int
	clicks  int
	last    int
	at      time.Time
	ax, ay  float64
	sx, sy  float64
}

func (a *App) pointerEvent(m *wire.Message) {
	p := &a.mouse
	send := func(e Pointer) {
		if p.w != nil && p.w.OnPointer != nil {
			e.X, e.Y, e.Mods, e.Held = p.x, p.y, a.mods(), p.buttons > 0
			p.w.OnPointer(e)
		}
	}
	switch m.Op {
	case 0: // enter
		p.enter = m.Uint()
		p.w = a.windows[m.Uint()]
		p.x, p.y, p.buttons = m.Fixed(), m.Fixed(), 0
		if p.w != nil {
			a.point(p.w.cursor)
		}
		send(Pointer{Kind: Move})
	case 1:
		send(Pointer{Kind: Leave})
		p.w = nil
	case 2:
		m.Uint()
		p.x, p.y = m.Fixed(), m.Fixed()
		send(Pointer{Kind: Move})
	case 3:
		a.serial = m.Uint()
		m.Uint()
		button, down := int(m.Uint()), m.Uint() != 0
		if !down {
			p.buttons = max(0, p.buttons-1)
			send(Pointer{Kind: Release, Button: button, Clicks: p.clicks})
			return
		}
		p.buttons++
		if near := (p.x-p.ax)*(p.x-p.ax)+(p.y-p.ay)*(p.y-p.ay) < 25; near && p.last == button && time.Since(p.at) < 400*time.Millisecond {
			p.clicks++
		} else {
			p.clicks = 1
		}
		p.last, p.at, p.ax, p.ay = button, time.Now(), p.x, p.y
		send(Pointer{Kind: Press, Button: button, Clicks: p.clicks})
	case 4:
		m.Uint()
		if axis, v := m.Uint(), m.Fixed(); axis == 0 {
			p.sy += v
		} else {
			p.sx += v
		}
	case 5: // frame
		if p.sx != 0 || p.sy != 0 {
			e := Pointer{Kind: Scroll, ScrollX: p.sx, ScrollY: p.sy}
			p.sx, p.sy = 0, 0
			send(e)
		}
	}
}

// Cursor is the shape of the pointer, with the numbers of
// wp_cursor_shape_device_v1.
type Cursor uint32

const (
	Hidden     Cursor = 0
	Arrow      Cursor = 1
	Hand       Cursor = 4
	Wait       Cursor = 6
	Cross      Cursor = 8
	Text       Cursor = 9
	Grab       Cursor = 16
	Grabbed    Cursor = 17
	EastWest   Cursor = 26
	NorthSouth Cursor = 27
	Denied     Cursor = 15
)

// SetCursor changes the pointer over the window.
func (w *Window) SetCursor(c Cursor) {
	if w.cursor != c {
		w.cursor = c
		if w.app.mouse.w == w {
			w.app.point(c)
		}
	}
}

func (a *App) point(c Cursor) {
	switch {
	case c == Hidden:
		a.conn.Send(wire.New(a.pointer, 0).Uint(a.mouse.enter).Uint(0).Int(0).Int(0))
	case a.shape != 0:
		a.conn.Send(wire.New(a.shape, 1).Uint(a.mouse.enter).Uint(uint32(c)))
	}
}
