// Package canvas is an image to draw into. Its pixels are those of a Wayland
// buffer and of a screen: 32 bits with premultiplied alpha, blue first in
// memory.
package canvas

import (
	"image"
	"image/color"
	"math"
)

// Color is alpha, red, green and blue from the highest byte down, the colors
// multiplied with alpha.
type Color uint32

// RGB returns an opaque color, for example of 0xffcc25.
func RGB(v uint32) Color { return Color(0xff000000 | v) }

// Alpha returns the color with less opacity, 0 to 255.
func (c Color) Alpha(a uint8) Color { return Color(scale(uint32(c), uint32(a))) }

// Opaque tells whether nothing shows through.
func (c Color) Opaque() bool { return c>>24 == 255 }

func (c Color) RGBA() (r, g, b, a uint32) {
	return uint32(c>>16&255) * 0x101, uint32(c>>8&255) * 0x101, uint32(c&255) * 0x101, uint32(c>>24) * 0x101
}

// scale multiplies all four parts with a/255.
func scale(p, a uint32) uint32 {
	rb := (p&0xff00ff)*a + 0x800080
	rb = (rb + rb>>8&0xff00ff) >> 8 & 0xff00ff
	ag := (p>>8&0xff00ff)*a + 0x800080
	ag = (ag + ag>>8&0xff00ff) & 0xff00ff00
	return rb | ag
}

func over(d, s uint32) uint32 { return s + scale(d, 255-s>>24) }

// Image is a picture of W by H pixels, with a row every Stride of them.
type Image struct {
	Pix          []uint32
	Stride, W, H int
}

// New makes a transparent picture.
func New(w, h int) *Image {
	w, h = max(w, 0), max(h, 0)
	return &Image{Pix: make([]uint32, w*h), Stride: w, W: w, H: h}
}

func (m *Image) Bounds() image.Rectangle { return image.Rect(0, 0, m.W, m.H) }

func (m *Image) ColorModel() color.Model { return color.RGBAModel }

func (m *Image) At(x, y int) color.Color {
	if x < 0 || y < 0 || x >= m.W || y >= m.H {
		return color.RGBA{}
	}
	p := m.Pix[y*m.Stride+x]
	return color.RGBA{byte(p >> 16), byte(p >> 8), byte(p), byte(p >> 24)}
}

// Sub returns a part of the picture, which shares its pixels.
func (m *Image) Sub(r image.Rectangle) *Image {
	r = r.Intersect(m.Bounds())
	if r.Empty() {
		return &Image{}
	}
	return &Image{Pix: m.Pix[r.Min.Y*m.Stride+r.Min.X:], Stride: m.Stride, W: r.Dx(), H: r.Dy()}
}

// Row returns the pixels x0 to x1 of a row.
func (m *Image) Row(y, x0, x1 int) []uint32 { return m.Pix[y*m.Stride+x0 : y*m.Stride+x1] }

// Fill replaces the pixels.
func (m *Image) Fill(r image.Rectangle, c Color) {
	r = r.Intersect(m.Bounds())
	if r.Empty() {
		return
	}
	first := m.Row(r.Min.Y, r.Min.X, r.Max.X)
	for i := range first {
		first[i] = uint32(c)
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		copy(m.Row(y, r.Min.X, r.Max.X), first)
	}
}

// Blend draws a color over the pixels.
func (m *Image) Blend(r image.Rectangle, c Color) {
	if c.Opaque() {
		m.Fill(r, c)
		return
	}
	r = r.Intersect(m.Bounds())
	if c == 0 || r.Empty() {
		return
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := m.Row(y, r.Min.X, r.Max.X)
		for i, d := range row {
			row[i] = over(d, uint32(c))
		}
	}
}

// clip makes a rectangle at p for a part of a source.
func (m *Image) clip(p image.Point, src *Image, sr image.Rectangle) (image.Rectangle, image.Point) {
	shift := p.Sub(sr.Min)
	r := sr.Intersect(src.Bounds()).Add(shift).Intersect(m.Bounds())
	return r, r.Min.Sub(shift)
}

// Copy replaces the pixels at p with those of a source.
func (m *Image) Copy(p image.Point, src *Image, sr image.Rectangle) {
	r, sp := m.clip(p, src, sr)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		copy(m.Row(y, r.Min.X, r.Max.X), src.Row(sp.Y+y-r.Min.Y, sp.X, sp.X+r.Dx()))
	}
}

// Draw draws a source over the pixels at p.
func (m *Image) Draw(p image.Point, src *Image, sr image.Rectangle) {
	r, sp := m.clip(p, src, sr)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := m.Row(y, r.Min.X, r.Max.X)
		from := src.Row(sp.Y+y-r.Min.Y, sp.X, sp.X+len(row))
		for i, s := range from {
			switch s >> 24 {
			case 255:
				row[i] = s
			case 0:
				if s != 0 {
					row[i] = over(row[i], s)
				}
			default:
				row[i] = over(row[i], s)
			}
		}
	}
}

// Scale draws the part sr of a source over dr, bigger or smaller. Only the
// pixels in clip change.
func (m *Image) Scale(dr image.Rectangle, src *Image, sx, sy, sw, sh float64, clip image.Rectangle) {
	r := dr.Intersect(clip).Intersect(m.Bounds())
	if r.Empty() || src.W == 0 || src.H == 0 || dr.Empty() {
		return
	}
	const one = 1 << 8
	fx, fy := sw/float64(dr.Dx()), sh/float64(dr.Dy())
	at := func(i int, start, f float64, limit int) (int, int, uint32) {
		p := int(math.Round((start + (float64(i)+0.5)*f - 0.5) * one))
		p = max(0, min(p, (limit-1)*one))
		a := p >> 8
		return a, min(a+1, limit-1), uint32(p & 255)
	}
	type column struct {
		a, b int
		f    uint32
	}
	columns := make([]column, r.Dx())
	for i := range columns {
		columns[i].a, columns[i].b, columns[i].f = at(r.Min.X-dr.Min.X+i, sx, fx, src.W)
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		ya, yb, f := at(y-dr.Min.Y, sy, fy, src.H)
		top, bottom := src.Row(ya, 0, src.W), src.Row(yb, 0, src.W)
		row := m.Row(y, r.Min.X, r.Max.X)
		for i, c := range columns {
			s := mix(mix(top[c.a], top[c.b], c.f), mix(bottom[c.a], bottom[c.b], c.f), f)
			if s>>24 != 255 {
				s = over(row[i], s)
			}
			row[i] = s
		}
	}
}

// mix is a at 0 and nearly b at 255.
func mix(a, b, f uint32) uint32 {
	if a == b || f == 0 {
		return a
	}
	rb := ((a&0xff00ff)*(256-f) + (b&0xff00ff)*f) >> 8 & 0xff00ff
	ag := ((a>>8&0xff00ff)*(256-f) + (b>>8&0xff00ff)*f) & 0xff00ff00
	return rb | ag
}

// SetRGBA replaces the pixels at p with those of a Go image.
func (m *Image) SetRGBA(p image.Point, src *image.RGBA, sr image.Rectangle) {
	shift := p.Sub(sr.Min)
	r := sr.Intersect(src.Rect).Add(shift).Intersect(m.Bounds())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		row := m.Row(y, r.Min.X, r.Max.X)
		from := src.Pix[src.PixOffset(r.Min.X-shift.X, y-shift.Y):]
		from = from[:4*len(row)]
		for i := range row {
			s := from[4*i : 4*i+4 : 4*i+4]
			row[i] = uint32(s[3])<<24 | uint32(s[0])<<16 | uint32(s[1])<<8 | uint32(s[2])
		}
	}
}

// Round draws a rectangle with round corners over the pixels.
func (m *Image) Round(r image.Rectangle, radius float64, c Color) {
	radius = min(radius, float64(min(r.Dx(), r.Dy()))/2)
	n := int(math.Ceil(radius))
	m.Blend(image.Rect(r.Min.X, r.Min.Y+n, r.Max.X, r.Max.Y-n), c)
	for i := range n {
		dy := radius - float64(i) - 0.5
		for _, y := range [2]int{r.Min.Y + i, r.Max.Y - 1 - i} {
			if y < 0 || y >= m.H {
				continue
			}
			m.Blend(image.Rect(r.Min.X+n, y, r.Max.X-n, y+1), c)
			for j := range n {
				dx := radius - float64(j) - 0.5
				a := max(0, min(1, radius-math.Hypot(dx, dy)+0.5))
				if a == 0 {
					continue
				}
				edge := c.Alpha(uint8(a*255 + 0.5))
				m.set(r.Min.X+j, y, edge)
				m.set(r.Max.X-1-j, y, edge)
			}
		}
	}
}

func (m *Image) set(x, y int, c Color) {
	if x >= 0 && x < m.W {
		p := &m.Pix[y*m.Stride+x]
		*p = over(*p, uint32(c))
	}
}

// Line draws a line with round ends over the pixels.
func (m *Image) Line(x0, y0, x1, y1, width float64, c Color) {
	half := width / 2
	r := image.Rect(int(min(x0, x1)-half-1), int(min(y0, y1)-half-1), int(max(x0, x1)+half+2), int(max(y0, y1)+half+2)).Intersect(m.Bounds())
	dx, dy := x1-x0, y1-y0
	length := dx*dx + dy*dy
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			px, py := float64(x)+0.5-x0, float64(y)+0.5-y0
			t := 0.0
			if length > 0 {
				t = max(0, min(1, (px*dx+py*dy)/length))
			}
			if a := half + 0.5 - math.Hypot(px-t*dx, py-t*dy); a > 0 {
				m.set(x, y, c.Alpha(uint8(min(a, 1)*255+0.5)))
			}
		}
	}
}
