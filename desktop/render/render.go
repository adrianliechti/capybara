// Package render puts the pictures of windows together. The compositor says
// what is where, and a Renderer draws it: with the CPU, or with a GPU.
package render

import (
	"image"

	"github.com/adrianliechti/capybara/desktop/canvas"
)

// Texture is a picture that is drawn again and again.
type Texture struct {
	Image  *canvas.Image
	Opaque bool

	changed []image.Rectangle // not yet drawn anywhere
	stale   []image.Rectangle // not yet seen by the renderer
	Data    any               // of the renderer
}

// FromRGBA makes a texture of a Go image.
func FromRGBA(m *image.RGBA) *Texture {
	t := NewTexture(m.Rect.Dx(), m.Rect.Dy())
	t.Image.SetRGBA(image.Point{}, m, m.Rect)
	t.Opaque = m.Opaque()
	return t
}

// NewTexture makes a transparent texture.
func NewTexture(w, h int) *Texture {
	t := &Texture{Image: canvas.New(w, h)}
	t.Changed(t.Image.Bounds())
	return t
}

// Changed says that pixels are different.
func (t *Texture) Changed(r image.Rectangle) {
	r = r.Intersect(t.Image.Bounds())
	t.changed = Add(t.changed, r)
	t.stale = Add(t.stale, r)
}

// Stale returns what a renderer has to load again, once.
func (t *Texture) Stale() []image.Rectangle {
	r := t.stale
	t.stale = nil
	return r
}

// Quad is a picture, or a color, at a place of the screen.
type Quad struct {
	Texture        *Texture // nil for a color
	Color          canvas.Color
	SX, SY, SW, SH float64 // the part of the texture
	At             image.Rectangle
}

// Plain makes a quad of the whole texture, pixel by pixel.
func Plain(t *Texture, at image.Point) Quad {
	return Quad{Texture: t, SW: float64(t.Image.W), SH: float64(t.Image.H), At: t.Image.Bounds().Add(at)}
}

func (q *Quad) opaque() bool {
	if q.Texture != nil {
		return q.Texture.Opaque
	}
	return q.Color.Opaque()
}

// plain tells whether a pixel of the texture is one of the screen.
func (q *Quad) plain() bool {
	return q.SW == float64(q.At.Dx()) && q.SH == float64(q.At.Dy()) && q.SX == float64(int(q.SX)) && q.SY == float64(int(q.SY))
}

// Renderer draws quads over each other, the first at the bottom. Only the
// pixels in changed have to be right afterwards.
type Renderer interface {
	Resize(w, h int) error
	Draw(quads []Quad, changed []image.Rectangle) error
	// Pixels returns the picture for screens that need it in memory. It is
	// valid until the next Draw.
	Pixels() *canvas.Image
	// Buffer returns the picture for screens that can show it where it is, or
	// nil.
	Buffer() *Buffer
	Name() string
}

// Software is the renderer without a GPU.
type Software struct{ screen *canvas.Image }

func (s *Software) Name() string { return "software" }

func (s *Software) Resize(w, h int) error {
	s.screen = canvas.New(w, h)
	return nil
}

func (s *Software) Pixels() *canvas.Image { return s.screen }

func (s *Software) Buffer() *Buffer { return nil }

func (s *Software) Draw(quads []Quad, changed []image.Rectangle) error {
	for i := range quads {
		if t := quads[i].Texture; t != nil {
			t.stale = nil
		}
	}
	Paint(s.screen, quads, changed)
	return nil
}

// Paint draws parts of a picture with the CPU.
func Paint(m *canvas.Image, quads []Quad, changed []image.Rectangle) {
	for _, r := range changed {
		if r = r.Intersect(m.Bounds()); !r.Empty() {
			paint(m, quads, r)
		}
	}
}

// lowest returns the first quad that shows in r: what an opaque one covers does
// not need drawing.
func lowest(quads []Quad, r image.Rectangle) int {
	for i := len(quads) - 1; i > 0; i-- {
		if q := &quads[i]; q.opaque() && r.In(q.At) {
			return i
		}
	}
	return 0
}

func paint(m *canvas.Image, quads []Quad, r image.Rectangle) {
	for i := lowest(quads, r); i < len(quads); i++ {
		q := &quads[i]
		part := r.Intersect(q.At)
		if part.Empty() {
			continue
		}
		switch {
		case q.Texture == nil:
			m.Blend(part, q.Color)
		case !q.plain():
			m.Scale(q.At, q.Texture.Image, q.SX, q.SY, q.SW, q.SH, part)
		default:
			from := part.Sub(q.At.Min).Add(image.Pt(int(q.SX), int(q.SY)))
			if q.Texture.Opaque {
				m.Copy(part.Min, q.Texture.Image, from)
			} else {
				m.Draw(part.Min, q.Texture.Image, from)
			}
		}
	}
}

// Damage finds what changed from one list of quads to the next.
type Damage struct{ last []Quad }

// Reset forgets the last list: everything changed.
func (d *Damage) Reset() { d.last = nil }

func (d *Damage) Next(quads []Quad, screen image.Rectangle) []image.Rectangle {
	var out []image.Rectangle
	add := func(r image.Rectangle) { out = Add(out, r.Intersect(screen)) }
	if d.last == nil {
		add(screen)
	} else {
		// Quads that are in both lists in the same order are unchanged.
		i := 0
		for _, q := range quads {
			j := i
			for j < len(d.last) && d.last[j] != q {
				j++
			}
			if j == len(d.last) {
				add(q.At)
				continue
			}
			for ; i < j; i++ {
				add(d.last[i].At)
			}
			i++
		}
		for ; i < len(d.last); i++ {
			add(d.last[i].At)
		}
	}
	seen := map[*Texture]bool{}
	for i := range quads {
		q := &quads[i]
		if q.Texture == nil {
			continue
		}
		for _, r := range q.Texture.changed {
			add(q.place(r))
		}
		seen[q.Texture] = true
	}
	for t := range seen {
		t.changed = nil
	}
	d.last = append(make([]Quad, 0, len(quads)), quads...)
	return out
}

// place returns where a part of the texture is on the screen.
func (q *Quad) place(r image.Rectangle) image.Rectangle {
	if q.plain() {
		return r.Sub(image.Pt(int(q.SX), int(q.SY))).Add(q.At.Min).Intersect(q.At)
	}
	if q.SW <= 0 || q.SH <= 0 {
		return q.At
	}
	fx, fy := float64(q.At.Dx())/q.SW, float64(q.At.Dy())/q.SH
	return image.Rect(int((float64(r.Min.X)-q.SX)*fx)-2, int((float64(r.Min.Y)-q.SY)*fy)-2,
		int((float64(r.Max.X)-q.SX)*fx)+3, int((float64(r.Max.Y)-q.SY)*fy)+3).Add(q.At.Min).Intersect(q.At)
}

// Add puts a rectangle to others. They can overlap a little, and there are
// never many.
func Add(list []image.Rectangle, r image.Rectangle) []image.Rectangle {
	if r.Empty() {
		return list
	}
	for i := 0; i < len(list); i++ {
		o := list[i]
		if r.In(o) {
			return list
		}
		if u := o.Union(r); area(u) <= area(o)+area(r) {
			list = append(list[:i:i], list[i+1:]...)
			r, i = u, -1
		}
	}
	list = append(list, r)
	if len(list) > 16 {
		all := list[0]
		for _, o := range list {
			all = all.Union(o)
		}
		return []image.Rectangle{all}
	}
	return list
}

func area(r image.Rectangle) int { return r.Dx() * r.Dy() }
