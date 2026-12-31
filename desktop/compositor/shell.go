package compositor

import (
	"fmt"
	"image"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/render"
)

// The colors are those of Capybara's console: ink on charcoal, and amber for
// the one thing that matters.
var (
	colorBack   = canvas.RGB(0x17191d)
	colorBar    = canvas.RGB(0x1d2024)
	colorPaper  = canvas.RGB(0x23262b)
	colorRaised = canvas.RGB(0x2d3138)
	colorEdge   = canvas.RGB(0x3a3f47)
	colorInk    = canvas.RGB(0xf5f4ed)
	colorDim    = canvas.RGB(0x8b9099)
	colorAmber  = canvas.RGB(0xffcc25)
)

// shell is what the desktop draws itself.
type shell struct {
	s     *Server
	fonts [2]*canvas.Font // regular and medium
	big   *canvas.Font
	scale int

	bar      *render.Texture
	barState string
	tabs     []tab
	mark     image.Rectangle

	open    bool
	text    string
	chosen  int
	found   []Entry
	list    *render.Texture
	listKey string

	move move

	clicked   time.Time
	clickedOn any
}

type tab struct {
	w  *window
	at image.Rectangle // in units
	x  image.Rectangle // to close it
}

func (h *shell) init(s *Server) {
	h.s = s
	h.show()
}

// font loads the typefaces for the scale of the screen.
func (h *shell) font() {
	if h.scale == h.s.scale {
		return
	}
	h.scale = h.s.scale
	k := float64(h.scale)
	h.fonts = [2]*canvas.Font{canvas.NewFont(canvas.Regular, 13*k), canvas.NewFont(canvas.Medium, 13*k)}
	h.big = canvas.NewFont(canvas.Regular, 17*k)
}

// clock draws the bar when a minute is over.
func (h *shell) clock() {
	for {
		now := time.Now()
		time.Sleep(now.Truncate(time.Minute).Add(time.Minute + 50*time.Millisecond).Sub(now))
		h.s.mu.Lock()
		if h.s.closed {
			h.s.mu.Unlock()
			return
		}
		h.s.change()
		h.s.mu.Unlock()
	}
}

// double tells whether this is the second click on something.
func (h *shell) double(on any) bool {
	again := h.clickedOn == on && time.Since(h.clicked) < 400*time.Millisecond
	h.clicked, h.clickedOn = time.Now(), on
	if again {
		h.clickedOn = nil
	}
	return again
}

// grow makes a rectangle of units one of pixels.
func grow(r image.Rectangle, k int) image.Rectangle {
	return image.Rectangle{Min: r.Min.Mul(k), Max: r.Max.Mul(k)}
}

// cross draws the sign to close something in the middle of r.
func cross(m *canvas.Image, r image.Rectangle, k int, c canvas.Color) {
	x, y, d, f := float64(r.Min.X+r.Max.X)/2, float64(r.Min.Y+r.Max.Y)/2, 4*float64(k), 1.3*float64(k)
	m.Line(x-d, y-d, x+d, y+d, f, c)
	m.Line(x-d, y+d, x+d, y-d, f, c)
}

// frame is the title and the edges of a window.
type frame struct {
	t     *render.Texture
	state string
}

func (f *frame) draw(w *window, active bool, q []render.Quad) []render.Quad {
	top, side := w.insets()
	if top == 0 {
		return q
	}
	h := &w.server().shell
	h.font()
	k := h.scale
	r := w.outer()
	over := h.s.seat.target == w && h.s.seat.part == partClose
	state := fmt.Sprint(r.Dx(), k, active, over, w.title)
	if f.t == nil || f.state != state {
		f.state = state
		if f.t == nil || f.t.Image.W != r.Dx()*k || f.t.Image.H != top*k {
			f.t = render.NewTexture(r.Dx()*k, top*k)
		}
		m := f.t.Image
		m.Fill(m.Bounds(), colorEdge)
		m.Fill(image.Rect(k, k, m.W-k, m.H), colorPaper)
		font, ink := h.fonts[0], colorDim
		if active {
			ink = colorInk
		}
		title := font.Fit(w.name(), m.W-2*titleHeight*k)
		m.Text(font, (m.W-font.Width(title))/2, font.Middle(0, m.H), title, ink)
		x := image.Rect(m.W-titleHeight*k, k, m.W-k, m.H)
		if over {
			m.Fill(x, colorRaised)
			cross(m, x, k, colorAmber)
		} else {
			cross(m, x, k, colorDim)
		}
		f.t.Opaque = true
		f.t.Changed(m.Bounds())
	}
	edge := func(x0, y0, x1, y1 int) {
		q = append(q, render.Quad{Color: colorEdge, At: grow(image.Rect(x0, y0, x1, y1), k)})
	}
	edge(r.Min.X, r.Min.Y+top, r.Min.X+side, r.Max.Y)
	edge(r.Max.X-side, r.Min.Y+top, r.Max.X, r.Max.Y)
	edge(r.Min.X, r.Max.Y-side, r.Max.X, r.Max.Y)
	return append(q, render.Plain(f.t, r.Min.Mul(k)))
}

func (w *window) name() string {
	if w.title != "" {
		return w.title
	}
	return w.app
}

// drop shows where a window would go.
func (h *shell) drop(q []render.Quad) []render.Quad {
	a := h.s.area()
	switch h.move.target {
	case modeNormal:
		return q
	case modeLeft:
		a.Max.X = h.s.w / 2
	case modeRight:
		a.Min.X = h.s.w / 2
	}
	return append(q, render.Quad{Color: colorAmber.Alpha(40), At: grow(a.Inset(6), h.s.scale)})
}

// ordered returns the windows in the order they were opened, for the bar.
func (h *shell) ordered() []*window {
	var list []*window
	for _, t := range h.tabs {
		for _, w := range h.s.windows {
			if t.w == w {
				list = append(list, w)
			}
		}
	}
	for _, w := range h.s.windows {
		known := w.group != nil
		for _, o := range list {
			known = known || o == w
		}
		if !known {
			list = append(list, w)
		}
	}
	return list
}

func (h *shell) drawBar(q []render.Quad) []render.Quad {
	h.font()
	k := h.scale
	s := h.s
	active := s.focused()
	if h.open {
		active = nil
	}
	mouse := image.Pt(-1, -1)
	if s.seat.part == partBar {
		mouse = image.Pt(int(s.seat.x), int(s.seat.y))
	}
	now := time.Now().Format("15:04")
	h.mark = image.Rect(0, 0, 36, barHeight)
	list := h.ordered()
	room := s.w - h.mark.Max.X - 64
	width := 0
	if len(list) > 0 {
		width = min(200, room/len(list))
	}
	h.tabs = h.tabs[:0]
	var key strings.Builder
	fmt.Fprint(&key, s.w, k, now, h.open, mouse.In(h.mark))
	for i, w := range list {
		at := image.Rect(h.mark.Max.X+i*width, 0, h.mark.Max.X+(i+1)*width, barHeight)
		t := tab{w: w, at: at, x: image.Rect(at.Max.X-24, 0, at.Max.X, barHeight)}
		h.tabs = append(h.tabs, t)
		fmt.Fprint(&key, "|", w.name(), w == active, w.minimized, mouse.In(at), mouse.In(t.x))
	}
	if h.bar == nil || key.String() != h.barState {
		h.barState = key.String()
		if h.bar == nil || h.bar.Image.W != s.w*k || h.bar.Image.H != barHeight*k {
			h.bar = render.NewTexture(s.w*k, barHeight*k)
		}
		m := h.bar.Image
		m.Fill(m.Bounds(), colorBar)
		c := colorAmber
		if !h.open && !mouse.In(h.mark) {
			c = colorAmber.Alpha(220) | 0xff000000
		}
		d := 5 * k
		at := grow(h.mark, k)
		x, y := (at.Min.X+at.Max.X)/2, (at.Min.Y+at.Max.Y)/2
		m.Round(image.Rect(x-d, y-d, x+d, y+d), float64(d), c)
		for _, t := range h.tabs {
			at := grow(t.at, k)
			ink := colorDim
			if t.w == active {
				ink = colorInk
				m.Fill(at, colorPaper)
				m.Fill(image.Rect(at.Min.X, at.Max.Y-2*k, at.Max.X, at.Max.Y), colorAmber)
			} else if mouse.In(t.at) {
				m.Fill(at, colorPaper)
			}
			room := at.Dx() - 20*k
			if mouse.In(t.at) || t.w == active && t.w.mode == modeMaximized {
				room -= 16 * k
				c := colorDim
				if mouse.In(t.x) {
					c = colorAmber
				}
				cross(m, grow(t.x, k), k, c)
			}
			m.Text(h.fonts[0], at.Min.X+10*k, h.fonts[0].Middle(0, m.H), h.fonts[0].Fit(t.w.name(), room), ink)
		}
		m.Text(h.fonts[0], m.W-h.fonts[0].Width(now)-14*k, h.fonts[0].Middle(0, m.H), now, colorDim)
		h.bar.Opaque = true
		h.bar.Changed(m.Bounds())
	}
	return append(q, render.Plain(h.bar, image.Point{}))
}

func (h *shell) barPressed(code int, down bool) {
	p := image.Pt(int(h.s.seat.x), int(h.s.seat.y))
	if p.In(h.mark) {
		if down && code == keymap.ButtonLeft {
			h.toggle()
		}
		return
	}
	for _, t := range h.tabs {
		if !p.In(t.at) {
			continue
		}
		switch {
		case code == keymap.ButtonMiddle || p.In(t.x):
			if !down {
				t.w.close()
			}
		case !down || code != keymap.ButtonLeft:
		case h.double(t.w):
			if t.w.mode == modeMaximized {
				t.w.setMode(modeNormal)
			} else {
				t.w.setMode(modeMaximized)
			}
		default:
			h.s.raise(t.w)
		}
		return
	}
}

// Sizes of the launcher in units.
const (
	launcherWidth = 520
	searchHeight  = 52
	rowHeight     = 36
	rows          = 8
)

func (h *shell) box() image.Rectangle {
	w := min(launcherWidth, h.s.w-20)
	n := min(len(h.found), rows)
	height := searchHeight + n*rowHeight
	if n > 0 {
		height += 6
	}
	x, y := (h.s.w-w)/2, max(barHeight+10, h.s.h/5)
	return image.Rect(x, y, x+w, y+height)
}

type searchField struct{ image.Rectangle }

func (f searchField) Contains(x, y int) bool { return image.Pt(x, y).In(f.Rectangle) }

func (h *shell) search() searchField {
	r := h.box()
	r.Max.Y = r.Min.Y + searchHeight
	return searchField{r}
}

func (h *shell) show() {
	h.open, h.text, h.chosen = true, "", 0
	h.find()
	h.s.refocus()
	h.s.change()
}

func (h *shell) close() {
	if h.open && len(h.s.windows) > 0 {
		h.open = false
		h.s.refocus()
		if w := h.s.focused(); w != nil {
			w.configure()
		}
		h.s.change()
	}
}

func (h *shell) toggle() {
	if h.open {
		h.close()
	} else {
		h.show()
	}
}

func (h *shell) find() {
	h.found = search(h.s.opt.Entries, h.text)
	h.chosen = max(0, min(h.chosen, len(h.found)-1))
}

func (h *shell) key(code int, mods keymap.Mods) {
	sym := h.s.opt.Keymap.Sym(code, mods)
	switch code {
	case keymap.KeyEsc:
		if h.text != "" {
			h.text, h.chosen = "", 0
			h.find()
		} else {
			h.close()
		}
	case keymap.KeyEnter, keymap.KeyKPEnter:
		h.run()
	case keymap.KeyUp:
		h.chosen = max(0, h.chosen-1)
	case keymap.KeyDown, keymap.KeyTab:
		h.chosen = max(0, min(h.chosen+1, len(h.found)-1))
	case keymap.KeyBackspace:
		if _, n := utf8.DecodeLastRuneInString(h.text); n > 0 {
			h.text, h.chosen = h.text[:len(h.text)-n], 0
			h.find()
		}
	default:
		if r := sym.Rune(); r >= ' ' && mods&(keymap.Ctrl|keymap.Alt|keymap.Super) == 0 {
			h.text, h.chosen = h.text+string(r), 0
			h.find()
		}
	}
}

func (h *shell) run() {
	if h.chosen < len(h.found) {
		h.s.start_(h.found[h.chosen])
		h.text, h.chosen = "", 0
		h.find()
		h.close()
	}
}

// row returns which line of the list the pointer is on, or -1.
func (h *shell) row() int {
	y := int(h.s.seat.y) - h.search().Max.Y
	if i := y / rowHeight; y >= 0 && i < min(len(h.found), rows) {
		return i
	}
	return -1
}

func (h *shell) pointed(p part_) {
	if p == partLauncher {
		if i := h.row(); i >= 0 {
			h.chosen = i
		}
	}
}

func (h *shell) click() {
	if i := h.row(); i >= 0 {
		h.chosen = i
		h.run()
	}
}

func (h *shell) drawLauncher(q []render.Quad) []render.Quad {
	h.font()
	k := h.scale
	r := h.box()
	key := fmt.Sprint(r, k, h.text, h.chosen, h.found)
	if h.list == nil || key != h.listKey {
		h.listKey = key
		if h.list == nil || h.list.Image.W != r.Dx()*k || h.list.Image.H != r.Dy()*k {
			h.list = render.NewTexture(r.Dx()*k, r.Dy()*k)
		}
		m := h.list.Image
		m.Fill(m.Bounds(), 0)
		radius := 8 * float64(k)
		m.Round(m.Bounds(), radius, colorEdge)
		m.Round(m.Bounds().Inset(k), radius-float64(k), colorPaper)
		x, y := 20*k, h.big.Middle(0, searchHeight*k)
		end := m.Text(h.big, x, y, h.big.Fit(h.text, m.W-3*x), colorInk)
		if h.text == "" {
			m.Text(h.big, x+4*k, y, "Search", colorDim)
		}
		m.Fill(image.Rect(end+k, 16*k, end+3*k, (searchHeight-16)*k), colorAmber)
		if len(h.found) > 0 {
			m.Fill(image.Rect(k, searchHeight*k-k, m.W-k, searchHeight*k), colorEdge)
		}
		first := max(0, h.chosen-rows+1)
		for i := range min(len(h.found), rows) {
			e := h.found[first+i]
			at := image.Rect(k, (searchHeight+i*rowHeight)*k, m.W-k, (searchHeight+(i+1)*rowHeight)*k)
			font := h.fonts[0]
			if first+i == h.chosen {
				m.Fill(at, colorRaised)
				m.Fill(image.Rect(at.Min.X, at.Min.Y+8*k, at.Min.X+3*k, at.Max.Y-8*k), colorAmber)
				font = h.fonts[1]
			}
			base := font.Middle(at.Min.Y, at.Dy())
			end := m.Text(font, x, base, font.Fit(e.Name, m.W/2), colorInk)
			about := h.fonts[0].Fit(e.Comment, m.W-end-2*x)
			m.Text(h.fonts[0], m.W-x-h.fonts[0].Width(about), base, about, colorDim)
		}
		h.list.Changed(m.Bounds())
	}
	return append(q, render.Plain(h.list, r.Min.Mul(k)))
}
