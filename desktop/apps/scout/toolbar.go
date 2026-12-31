package main

import (
	"image"

	"github.com/adrianliechti/scout/internal/engine"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/window"
)

const barHeight = 36

var (
	paper = canvas.RGB(0x23262b)
	field = canvas.RGB(0x1b1e22)
	edge  = canvas.RGB(0x3a3f47)
	ink   = canvas.RGB(0xf5f4ed)
	dim   = canvas.RGB(0x8b9099)
	amber = canvas.RGB(0xffcc25)
)

// toolbar has three buttons and the address.
type toolbar struct {
	v          *view
	loc        engine.Location
	text       []rune
	at, from   int // the cursor, and where the selection began
	focus      bool
	first      int // the first character that shows
	over       bool
	hot        int // the button under the pointer, or -1
	dragging   bool
	pageCursor window.Cursor

	t     *render.Texture
	font  *canvas.Font
	scale int

	said     string
	caption_ *render.Texture
}

func (b *toolbar) init(v *view) { b.v, b.hot, b.pageCursor = v, -1, window.Arrow }

func (b *toolbar) location(l engine.Location) {
	b.loc = l
	if !b.focus {
		b.set(l.URL)
	}
}

func (b *toolbar) set(s string) {
	b.text = []rune(s)
	b.at, b.from, b.first = len(b.text), len(b.text), 0
}

// edit begins with the whole address selected.
func (b *toolbar) edit() {
	b.focus = true
	b.from, b.at = 0, len(b.text)
}

func (b *toolbar) leave() {
	b.focus = false
	b.set(b.loc.URL)
}

// box is where the address is, in units.
func (b *toolbar) box() image.Rectangle {
	w, _, _ := b.v.w.Size()
	return image.Rect(3*barHeight+4, 6, w-8, barHeight-6)
}

func (b *toolbar) load(s int) {
	if b.scale != s {
		b.scale, b.font = s, canvas.NewFont(canvas.Regular, 13*float64(s))
	}
}

func (b *toolbar) draw(width, s int) *render.Texture {
	b.load(s)
	if b.t == nil || b.t.Image.W != width || b.t.Image.H != barHeight*s {
		b.t = render.NewTexture(width, barHeight*s)
		b.t.Opaque = true
	}
	m := b.t.Image
	m.Fill(m.Bounds(), paper)
	m.Fill(image.Rect(0, m.H-s, m.W, m.H), edge)
	k := float64(s)
	for i := range 3 {
		x, y := (float64(i)+0.5)*barHeight*k, float64(barHeight)*k/2
		c := dim
		if i == 0 && !b.loc.CanGoBack || i == 1 && !b.loc.CanGoForward {
			c = edge
		} else if b.hot == i {
			c = amber
		}
		d := 4.5 * k
		switch i {
		case 0:
			m.Line(x+d/2, y-d, x-d/2, y, 1.6*k, c)
			m.Line(x-d/2, y, x+d/2, y+d, 1.6*k, c)
		case 1:
			m.Line(x-d/2, y-d, x+d/2, y, 1.6*k, c)
			m.Line(x+d/2, y, x-d/2, y+d, 1.6*k, c)
		case 2:
			if b.loc.Loading {
				m.Line(x-d, y-d, x+d, y+d, 1.6*k, c)
				m.Line(x-d, y+d, x+d, y-d, 1.6*k, c)
				break
			}
			// Three quarters of a circle with a tip.
			points := [][2]float64{{0.7, -0.7}, {0, -1}, {-0.7, -0.7}, {-1, 0}, {-0.7, 0.7}, {0, 1}, {0.7, 0.7}, {1, 0}}
			for j := range len(points) - 1 {
				p, q := points[j], points[j+1]
				m.Line(x+p[0]*d*1.1, y+p[1]*d*1.1, x+q[0]*d*1.1, y+q[1]*d*1.1, 1.5*k, c)
			}
			m.Line(x+0.8*d, y-0.75*d, x+0.8*d, y-1.6*d, 1.5*k, c)
			m.Line(x+0.8*d, y-0.75*d, x-0.1*d, y-0.75*d, 1.5*k, c)
		}
	}
	r := b.box()
	box := image.Rectangle{Min: r.Min.Mul(s), Max: r.Max.Mul(s)}
	outline := edge
	if b.focus {
		outline = amber
	}
	m.Round(box, 5*k, outline)
	m.Round(box.Inset(s), 4*k, field)
	in := m.Sub(image.Rect(box.Min.X+9*s, box.Min.Y+s, box.Max.X-9*s, box.Max.Y-s))
	if in.W > 0 {
		b.drawText(in, s)
	}
	b.t.Changed(m.Bounds())
	return b.t
}

func (b *toolbar) drawText(m *canvas.Image, s int) {
	y := b.font.Middle(0, m.H)
	if len(b.text) == 0 && !b.focus {
		m.Text(b.font, 0, y, "Search or enter address", dim)
		return
	}
	if !b.focus {
		m.Text(b.font, 0, y, b.font.Fit(string(b.text), m.W), ink)
		return
	}
	// The cursor always shows.
	b.first = min(b.first, b.at)
	for b.font.Width(string(b.text[b.first:b.at])) > m.W-4*s {
		b.first++
	}
	x := func(i int) int {
		if i <= b.first {
			return 0
		}
		return b.font.Width(string(b.text[b.first:i]))
	}
	if b.at != b.from {
		m.Fill(image.Rect(x(min(b.at, b.from)), 3*s, x(max(b.at, b.from)), m.H-3*s), canvas.RGB(0x4a505a))
	}
	m.Text(b.font, 0, y, string(b.text[b.first:]), ink)
	m.Fill(image.Rect(x(b.at), 4*s, x(b.at)+max(s*3/2, 1), m.H-4*s), amber)
}

// caption is a small text over the page.
func (b *toolbar) caption(text string, width, s int) *render.Texture {
	if b.said != text || b.caption_ == nil {
		b.load(s)
		b.said = text
		text = b.font.Fit(text, width)
		b.caption_ = render.NewTexture(b.font.Width(text)+16*s, 22*s)
		m := b.caption_.Image
		m.Fill(m.Bounds(), paper)
		m.Text(b.font, 8*s, b.font.Middle(0, m.H), text, dim)
		b.caption_.Opaque = true
	}
	return b.caption_
}

// character returns which one is at a place.
func (b *toolbar) character(x float64) int {
	b.load(max(b.scale, 1))
	in := (x - float64(b.box().Min.X+9)) * float64(b.scale)
	for i := b.first; i < len(b.text); i++ {
		if float64(b.font.Width(string(b.text[b.first:i+1])))-float64(b.font.Width(string(b.text[i])))/2 > in {
			return i
		}
	}
	return len(b.text)
}

// pointer tells whether the event was for the toolbar.
func (b *toolbar) pointer(p window.Pointer) bool {
	inside := p.Kind != window.Leave && p.Y < float64(b.v.top()) && b.v.held == 0
	hot := -1
	if inside && p.X < 3*barHeight {
		hot = int(p.X) / barHeight
	}
	if inside != b.over || hot != b.hot {
		b.over, b.hot = inside, hot
		if !inside {
			b.v.w.SetCursor(b.pageCursor)
		}
		b.v.w.Redraw()
	}
	if b.dragging {
		b.at = b.character(p.X)
		b.dragging = p.Kind != window.Release
		b.v.w.Redraw()
		return true
	}
	if !inside {
		if p.Kind == window.Press && b.focus {
			b.leave()
			b.v.w.Redraw()
		}
		return false
	}
	in := image.Pt(int(p.X), int(p.Y)).In(b.box())
	if in {
		b.v.w.SetCursor(window.Text)
	} else {
		b.v.w.SetCursor(window.Arrow)
	}
	if p.Kind != window.Press || p.Button != window.Left {
		return true
	}
	defer b.v.w.Redraw()
	switch {
	case in && !b.focus, in && p.Clicks > 1:
		b.edit()
	case in:
		b.at = b.character(p.X)
		b.from, b.dragging = b.at, true
	case hot == 0:
		b.v.tab.Back()
	case hot == 1:
		b.v.tab.Forward()
	case hot == 2 && b.loc.Loading:
		b.v.tab.Stop()
	case hot == 2:
		b.v.tab.Reload()
	}
	return true
}

// replace puts a text where the selection is.
func (b *toolbar) replace(s string) {
	lo, hi := min(b.at, b.from), max(b.at, b.from)
	r := []rune(s)
	b.text = append(append(append([]rune(nil), b.text[:lo]...), r...), b.text[hi:]...)
	b.at = lo + len(r)
	b.from = b.at
}

func (b *toolbar) key(k window.Key) {
	move := func(to int) {
		b.at = max(0, min(to, len(b.text)))
		if k.Mods&window.Shift == 0 {
			b.from = b.at
		}
	}
	switch k.Name {
	case "Enter":
		b.focus = false
		if len(b.text) > 0 {
			b.v.tab.Navigate(string(b.text))
		}
		return
	case "Escape":
		b.leave()
		return
	case "ArrowLeft":
		move(b.at - 1)
		return
	case "ArrowRight":
		move(b.at + 1)
		return
	case "Home":
		move(0)
		return
	case "End":
		move(len(b.text))
		return
	case "Backspace", "Delete":
		if b.at == b.from {
			if k.Name == "Backspace" {
				b.from = max(0, b.at-1)
			} else {
				b.from = min(len(b.text), b.at+1)
			}
		}
		b.replace("")
		return
	}
	if k.Mods&window.Ctrl != 0 {
		app := b.v.b.app
		switch k.Name {
		case "a":
			b.edit()
		case "c", "x":
			if b.at != b.from {
				app.Copy(string(b.text[min(b.at, b.from):max(b.at, b.from)]))
				if k.Name == "x" {
					b.replace("")
				}
			}
		case "v":
			app.Paste(func(s string) {
				b.replace(s)
				b.v.w.Redraw()
			})
		}
		return
	}
	if k.Text != "" {
		b.replace(k.Text)
	}
}
