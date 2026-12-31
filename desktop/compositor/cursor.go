package compositor

import (
	"image"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// Shapes of wp_cursor_shape_device_v1.
const (
	shapeNone    = 0
	shapeDefault = 1
	shapePointer = 4
	shapeText    = 9
	shapeEW      = 26
	shapeNS      = 27
	shapeNESW    = 28
	shapeNWSE    = 29
	shapeMove    = 13
)

// cursor is the picture of the pointer: a shape, or a surface.
type cursor struct {
	s      *surface
	x, y   int // the point in the surface
	kind   uint32
	shapes map[uint32]*drawn
}

type drawn struct {
	t  *render.Texture
	at image.Point
}

func (u *cursor) shape(kind uint32) { u.kind, u.s = kind, nil }

func (u *cursor) set(s *surface, x, y int) {
	u.s, u.x, u.y, u.kind = s, x, y, shapeNone
	if s != nil && s.role == nil {
		s.role = cursorRole{}
	}
}

type cursorRole struct{}

func (cursorRole) commit(s *surface, next *state) bool {
	if u := &s.c.server.seat.cursor; u.s == s {
		u.x, u.y = u.x-next.shift.X, u.y-next.shift.Y
	}
	return true
}

func (cursorRole) applied(*surface) {}

func (u *cursor) draw(s *Server, quads []render.Quad) []render.Quad {
	at := image.Pt(int(s.seat.x*float64(s.scale)), int(s.seat.y*float64(s.scale)))
	if u.s != nil {
		if u.s.texture == nil {
			return quads
		}
		return append(quads, u.s.quad(at.Sub(image.Pt(u.x, u.y).Mul(s.scale))))
	}
	if u.kind == shapeNone {
		return quads
	}
	key := u.kind<<8 | uint32(s.scale)
	d := u.shapes[key]
	if d == nil {
		if u.shapes == nil {
			u.shapes = map[uint32]*drawn{}
		}
		d = drawShape(u.kind, s.scale)
		u.shapes[key] = d
	}
	return append(quads, render.Plain(d.t, at.Sub(d.at)))
}

// drawShape makes the few pointers that this desktop has: light lines with a
// dark edge.
func drawShape(kind uint32, scale int) *drawn {
	const size = 24
	t := render.NewTexture(size*scale, size*scale)
	k := float64(scale)
	type line [4]float64
	var lines []line
	at := image.Pt(12, 12)
	switch kind {
	case shapeText, 10:
		lines = []line{{12, 5, 12, 19}, {9.5, 4, 12, 5}, {14.5, 4, 12, 5}, {9.5, 20, 12, 19}, {14.5, 20, 12, 19}}
	case shapeEW, 18, 25, 30:
		lines = []line{{5, 12, 19, 12}, {5, 12, 8, 9}, {5, 12, 8, 15}, {19, 12, 16, 9}, {19, 12, 16, 15}}
	case shapeNS, 19, 22, 31:
		lines = []line{{12, 5, 12, 19}, {12, 5, 9, 8}, {12, 5, 15, 8}, {12, 19, 9, 16}, {12, 19, 15, 16}}
	case shapeNWSE, 21, 23:
		lines = []line{{7, 7, 17, 17}, {7, 7, 11, 7}, {7, 7, 7, 11}, {17, 17, 13, 17}, {17, 17, 17, 13}}
	case shapeNESW, 20, 24:
		lines = []line{{17, 7, 7, 17}, {17, 7, 13, 7}, {17, 7, 17, 11}, {7, 17, 11, 17}, {7, 17, 7, 13}}
	case shapeMove, 32, 16, 17:
		lines = []line{{5, 12, 19, 12}, {12, 5, 12, 19}}
	case 8, 7:
		lines = []line{{4, 12, 20, 12}, {12, 4, 12, 20}}
	}
	light, dark := canvas.RGB(0xffffff), canvas.RGB(0x101214)
	if lines == nil {
		at = image.Pt(3, 2)
		if kind == shapePointer {
			light = colorAmber
		}
		arrow(t.Image, k, light, dark)
	}
	for _, l := range lines {
		t.Image.Line(l[0]*k, l[1]*k, l[2]*k, l[3]*k, 3.5*k, dark)
	}
	for _, l := range lines {
		t.Image.Line(l[0]*k, l[1]*k, l[2]*k, l[3]*k, 1.5*k, light)
	}
	return &drawn{t, at.Mul(scale)}
}

// arrow draws the usual pointer, filled line by line.
func arrow(m *canvas.Image, k float64, light, dark canvas.Color) {
	points := [][2]float64{{3, 2}, {3, 18}, {7.2, 14.4}, {13.5, 14}}
	for i := range points {
		a, b := points[i], points[(i+1)%len(points)]
		m.Line(a[0]*k, a[1]*k, b[0]*k, b[1]*k, 3*k, dark)
	}
	inside := func(x, y float64) bool {
		in := false
		for i := range points {
			a, b := points[i], points[(i+1)%len(points)]
			if (a[1] > y) != (b[1] > y) && x < (b[0]-a[0])*(y-a[1])/(b[1]-a[1])+a[0] {
				in = !in
			}
		}
		return in
	}
	for y := range m.H {
		for x := range m.W {
			n := 0
			for i := range 16 {
				if inside((float64(x)+(float64(i%4)+0.5)/4)/k, (float64(y)+(float64(i/4)+0.5)/4)/k) {
					n++
				}
			}
			if n > 0 {
				m.Blend(image.Rect(x, y, x+1, y+1), light.Alpha(uint8(n*255/16)))
			}
		}
	}
}

type cursorShapes struct{}

func (cursorShapes) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1, 2:
		c.add(m.Uint(), cursorShape{})
	}
}

type cursorShape struct{}

func (cursorShape) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0:
		c.remove(m.Object)
	case 1:
		m.Uint()
		kind := m.Uint()
		if t := &c.server.seat; t.hover != nil && t.hover.c == c {
			t.cursor.shape(kind)
			c.server.change()
		}
	}
}
