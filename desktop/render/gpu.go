package render

import (
	"errors"
	"fmt"
	"image"
	"os"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/internal/device"
)

// GPU draws with the GPU behind a driver of the kernel. Everything that is the
// same for all of them is here.
type GPU struct {
	gpuDriver
	card     *os.File
	own      bool // to close it
	w, h     int
	screens  [2]gpuScreen // take turns, so nobody sees a picture in the making
	next     int
	textures map[*Texture]*gpuTexture
	frame    int
	memory   *canvas.Image     // for Pixels
	unread   []image.Rectangle // what it lacks
	vertices []vertex
	batches  []batch
}

// gpuDriver is what a kind of GPU does by itself.
type gpuDriver interface {
	// create makes a picture to draw from, or for a screen to draw into.
	create(w, h int, screen bool) (*picture, error)
	free(p *picture)
	// load takes parts of a texture that has the size of the picture.
	load(p *picture, from *canvas.Image, changed []image.Rectangle) error
	// draw draws triangles into parts of a picture. The rest of it stays.
	draw(to *picture, changed []image.Rectangle, batches []batch, vertices []vertex) error
	// read waits for the picture and returns parts of it.
	read(p *picture, to *canvas.Image, changed []image.Rectangle) error
}

// picture is an image in the memory of a GPU.
type picture struct {
	Buffer
	data   []byte // the memory, as the program sees it
	object uint32 // number of the memory for the GPU
	view   uint32 // of the driver
	screen bool
}

// Buffer is a picture that a screen can show without a copy, if both belong to
// the same card.
type Buffer struct {
	Card          *os.File
	Handle, Pitch uint32
	W, H          int
}

type gpuScreen struct {
	*picture
	stale []image.Rectangle // what it lacks
}

type gpuTexture struct {
	*picture
	seen int // the last frame with it
}

// vertex is a corner in pixels, with a place in the texture, from 0 to 1, or
// with a color.
type vertex struct{ X, Y, A, B, C, D float32 }

// batch is a number of triangles that are drawn in the same way.
type batch struct {
	texture *picture // nil for colors
	blend   bool     // or replace
	smooth  bool     // between pixels of the texture
	count   int      // vertices
}

// OpenGPU finds a driver for the GPU of a card that has a screen, or of the
// machine if it is nil.
func OpenGPU(card *os.File) (*GPU, error) {
	g := &GPU{card: card, textures: map[*Texture]*gpuTexture{}}
	if card == nil {
		var err error
		if g.card, err = os.OpenFile("/dev/dri/renderD128", os.O_RDWR, 0); err != nil {
			return nil, err
		}
		g.own = true
	}
	name, err := device.Driver(g.card)
	if err == nil {
		switch name {
		case "virtio_gpu":
			g.gpuDriver, err = newVirgl(g.card)
		default:
			err = fmt.Errorf("no renderer for %q", name)
		}
	}
	if err != nil {
		g.Close()
		return nil, err
	}
	return g, nil
}

func (g *GPU) Name() string {
	name, _ := device.Driver(g.card)
	return name
}

// Close is for a GPU that is not used again.
func (g *GPU) Close() error {
	if g.own {
		return g.card.Close()
	}
	return nil
}

func (g *GPU) Resize(w, h int) error {
	all := []image.Rectangle{image.Rect(0, 0, w, h)}
	for i := range g.screens {
		if p := g.screens[i].picture; p != nil {
			g.free(p)
		}
		p, err := g.create(w, h, true)
		if err != nil {
			return err
		}
		g.screens[i] = gpuScreen{p, all}
	}
	g.w, g.h, g.memory, g.unread = w, h, nil, all
	return nil
}

func (g *GPU) Draw(quads []Quad, changed []image.Rectangle) error {
	g.frame++
	for i := range quads {
		if t := quads[i].Texture; t != nil {
			if err := g.texture(t); err != nil {
				return err
			}
		}
	}
	// A picture that nobody shows any more leaves the GPU soon.
	for t, p := range g.textures {
		if g.frame-p.seen > 8 {
			g.drop(t)
		}
	}
	to := &g.screens[g.next]
	for _, r := range changed {
		to.stale = Add(to.stale, r)
		g.unread = Add(g.unread, r)
	}
	g.vertices, g.batches = g.vertices[:0], g.batches[:0]
	for _, r := range to.stale {
		g.collect(quads, r.Intersect(image.Rect(0, 0, g.w, g.h)))
	}
	if err := g.draw(to.picture, to.stale, g.batches, g.vertices); err != nil {
		return err
	}
	to.stale = nil
	g.next ^= 1
	for _, r := range changed {
		g.screens[g.next].stale = Add(g.screens[g.next].stale, r)
	}
	return nil
}

// texture brings a texture up to date.
func (g *GPU) texture(t *Texture) error {
	p := g.textures[t]
	if p != nil && (p.W != t.Image.W || p.H != t.Image.H) {
		g.drop(t)
		p = nil
	}
	changed := t.Stale()
	if p == nil {
		m, err := g.create(t.Image.W, t.Image.H, false)
		if err != nil {
			return err
		}
		p = &gpuTexture{picture: m}
		g.textures[t] = p
		changed = []image.Rectangle{t.Image.Bounds()}
	}
	p.seen = g.frame
	if len(changed) == 0 {
		return nil
	}
	return g.load(p.picture, t.Image, changed)
}

func (g *GPU) drop(t *Texture) {
	g.free(g.textures[t].picture)
	delete(g.textures, t)
}

// collect adds the triangles for a part of the screen.
func (g *GPU) collect(quads []Quad, r image.Rectangle) {
	if r.Empty() {
		return
	}
	for i := lowest(quads, r); i < len(quads); i++ {
		q := &quads[i]
		at := r.Intersect(q.At)
		if at.Empty() {
			continue
		}
		b := batch{blend: !q.opaque(), count: 6}
		x0, y0, x1, y1 := float32(at.Min.X), float32(at.Min.Y), float32(at.Max.X), float32(at.Max.Y)
		corners := [4]vertex{{X: x0, Y: y0}, {X: x1, Y: y0}, {X: x0, Y: y1}, {X: x1, Y: y1}}
		if q.Texture == nil {
			c := q.Color
			for i := range corners {
				v := &corners[i]
				v.A, v.B, v.C, v.D = float32(c>>16&255)/255, float32(c>>8&255)/255, float32(c&255)/255, float32(c>>24)/255
			}
		} else {
			b.texture, b.smooth = g.textures[q.Texture].picture, !q.plain()
			fx, fy := q.SW/float64(q.At.Dx()), q.SH/float64(q.At.Dy())
			for i := range corners {
				v := &corners[i]
				v.A = float32((q.SX + (float64(v.X)-float64(q.At.Min.X))*fx) / float64(b.texture.W))
				v.B = float32((q.SY + (float64(v.Y)-float64(q.At.Min.Y))*fy) / float64(b.texture.H))
			}
		}
		g.vertices = append(g.vertices, corners[0], corners[1], corners[2], corners[2], corners[1], corners[3])
		if n := len(g.batches); n > 0 {
			if o := &g.batches[n-1]; o.texture == b.texture && o.blend == b.blend && o.smooth == b.smooth {
				o.count += 6
				continue
			}
		}
		g.batches = append(g.batches, b)
	}
}

// Buffer returns the last picture.
func (g *GPU) Buffer() *Buffer { return &g.screens[g.next^1].Buffer }

func (g *GPU) Pixels() *canvas.Image {
	if g.memory == nil {
		g.memory = canvas.New(g.w, g.h)
	}
	if len(g.unread) != 0 {
		if g.read(g.screens[g.next^1].picture, g.memory, g.unread) == nil {
			g.unread = nil
		}
	}
	return g.memory
}

var errTooMuch = errors.New("too much for one picture")
