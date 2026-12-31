package canvas

import (
	"image"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gomedium"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// Font is a typeface of one size. It is for one goroutine.
type Font struct {
	face   font.Face
	glyphs map[rune]*glyph

	Ascent, Descent int
}

type glyph struct {
	at      image.Point // of the mask from the dot
	w, h    int
	mask    []byte
	advance fixed.Int26_6
}

var parse = sync.OnceValue(func() (f [3]*sfnt.Font) {
	for i, data := range [][]byte{goregular.TTF, gomedium.TTF, gomono.TTF} {
		f[i], _ = opentype.Parse(data)
	}
	return
})

// The typefaces that are always here.
const (
	Regular = iota
	Medium
	Mono
)

// NewFont returns a typeface with an em of size pixels.
func NewFont(typeface int, size float64) *Font {
	face, err := opentype.NewFace(parse()[typeface], &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingNone})
	if err != nil {
		panic(err) // of a file in the program
	}
	m := face.Metrics()
	return &Font{face: face, glyphs: map[rune]*glyph{}, Ascent: m.Ascent.Ceil(), Descent: m.Descent.Ceil()}
}

func (f *Font) glyph(r rune) *glyph {
	g := f.glyphs[r]
	if g != nil {
		return g
	}
	g = &glyph{}
	dr, mask, mp, advance, ok := f.face.Glyph(fixed.Point26_6{}, r)
	if !ok {
		dr, mask, mp, advance, ok = f.face.Glyph(fixed.Point26_6{}, 0xfffd)
	}
	if ok {
		g.at, g.w, g.h, g.advance = dr.Min, dr.Dx(), dr.Dy(), advance
		g.mask = make([]byte, g.w*g.h)
		for y := range g.h {
			for x := range g.w {
				_, _, _, a := mask.At(mp.X+x, mp.Y+y).RGBA()
				g.mask[y*g.w+x] = byte(a >> 8)
			}
		}
	}
	f.glyphs[r] = g
	return g
}

// Width returns how wide a text is.
func (f *Font) Width(s string) int {
	x, last := fixed.Int26_6(0), rune(-1)
	for _, r := range s {
		if last >= 0 {
			x += f.face.Kern(last, r)
		}
		x += f.glyph(r).advance
		last = r
	}
	return x.Ceil()
}

// Fit shortens a text to a width.
func (f *Font) Fit(s string, width int) string {
	if f.Width(s) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 0 {
		r = r[:len(r)-1]
		if t := string(r) + "…"; f.Width(t) <= width {
			return t
		}
	}
	return ""
}

// Text draws a text with its baseline at y and returns where it ends.
func (m *Image) Text(f *Font, x, y int, s string, c Color) int {
	dot, last := fixed.I(x), rune(-1)
	for _, r := range s {
		if last >= 0 {
			dot += f.face.Kern(last, r)
		}
		g := f.glyph(r)
		m.glyph(g, dot.Round()+g.at.X, y+g.at.Y, c)
		dot += g.advance
		last = r
	}
	return dot.Ceil()
}

func (m *Image) glyph(g *glyph, x, y int, c Color) {
	r := image.Rect(x, y, x+g.w, y+g.h).Intersect(m.Bounds())
	for py := r.Min.Y; py < r.Max.Y; py++ {
		row := m.Row(py, r.Min.X, r.Max.X)
		mask := g.mask[(py-y)*g.w+r.Min.X-x:]
		for i := range row {
			switch a := mask[i]; a {
			case 0:
			case 255:
				row[i] = over(row[i], uint32(c))
			default:
				row[i] = over(row[i], scale(uint32(c), uint32(a)))
			}
		}
	}
}

// Middle returns the baseline of a line of text in the middle of a height.
func (f *Font) Middle(y, h int) int { return y + (h+f.Ascent-f.Descent+1)/2 }
