package main

import (
	"image"
	"math"
	"sync"

	"github.com/adrianliechti/scout/browser"
	"github.com/adrianliechti/scout/devtools"
	"github.com/adrianliechti/scout/internal/engine"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
)

// page is what the engine shows: pictures of parts of the document in layers
// that move against each other when it scrolls. The window scrolls by itself
// and tells the engine, so a slow page does not slow it down.
type page struct {
	mu       sync.Mutex
	changed  func() // something is to be drawn
	frame    browser.CompositorFrame
	scale    float64
	layers   []browser.CompositorLayer
	tiles    map[browser.TileRef]*tile
	next     int
	scroller []browser.Scroller
	back     canvas.Color

	x, y, shift float64 // where the window scrolled, in CSS pixels
	seq         uint64
}

type tile struct {
	n          int
	x, y, w, h float64 // w and h are 0 if a pixel is a pixel
	t          *render.Texture
}

func newPage(changed func()) *page {
	return &page{changed: changed, back: canvas.RGB(0xffffff), scale: 1}
}

// load puts new pixels into a tile.
func (t *tile) load(size image.Point, m *image.RGBA, whole bool) {
	if t.t == nil || whole || t.t.Image.W != size.X || t.t.Image.H != size.Y {
		t.t = render.NewTexture(size.X, size.Y)
		t.t.Opaque = true
	}
	t.t.Image.SetRGBA(m.Rect.Min, m, m.Rect)
	t.t.Changed(m.Rect)
	t.t.Opaque = (t.t.Opaque || m.Rect.Size() == size) && m.Opaque()
	if whole && m.Rect.Size() != size {
		t.t.Opaque = false
	}
}

// ShowFrame takes a frame of the engine. Its pictures are only lent.
func (p *page) ShowFrame(f browser.CompositorFrame, s engine.ScrollState) {
	if f.Deferred {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	defer p.changed()
	p.scale = f.Scale
	if s.UserSeq != p.seq {
		p.y = max(0, p.y+s.Shift-p.shift) // the page moved under a newer scroll
	} else if s.PageScrolled {
		p.x, p.y = s.X, s.Y
	}
	p.shift = s.Shift
	if f.Reset || p.tiles == nil {
		p.tiles, p.layers = map[browser.TileRef]*tile{}, nil
	}
	if f.LayersChanged {
		keep := make(map[int]bool, len(f.Layers))
		for _, l := range f.Layers {
			keep[l.ID] = true
		}
		for ref := range p.tiles {
			if !keep[ref.Layer] {
				delete(p.tiles, ref)
			}
		}
		p.layers = append(p.layers[:0], f.Layers...)
	}
	if f.ScrollersChanged {
		p.scroller = append(p.scroller[:0], f.Scrollers...)
	}
	for _, r := range f.Drops {
		delete(p.tiles, r)
	}
	at := func(ref browser.TileRef) *tile {
		t := p.tiles[ref]
		if t == nil {
			p.next++
			t = &tile{n: p.next}
			p.tiles[ref] = t
		}
		return t
	}
	for _, u := range f.Tiles {
		t := at(u.TileRef)
		t.x, t.y = float64(u.X*f.TileSize)/f.Scale, float64(u.Y*f.TileSize)/f.Scale
		t.load(u.Size, u.Image, false)
	}
	for _, c := range f.Contents {
		ref := browser.TileRef{Layer: c.Layer}
		if c.Image == nil {
			delete(p.tiles, ref)
			continue
		}
		t := at(ref)
		t.x, t.y, t.w, t.h = c.X, c.Y, c.W, c.H
		if patch := c.Patch(); patch != nil {
			t.load(c.ContentSize(), patch, c.Damage == nil)
		}
	}
	b := f.Background
	p.back = canvas.RGB(uint32(b.R)<<16 | uint32(b.G)<<8 | uint32(b.B))
	p.frame = f
	p.frame.Tiles, p.frame.Contents, p.frame.Drops, p.frame.Layers = nil, nil, nil, nil
	p.clamp()
}

func (p *page) clamp() {
	p.x = max(0, min(p.x, p.frame.Width-p.frame.ViewportWidth))
	p.y = max(0, min(p.y, p.frame.Height-p.frame.ViewportHeight))
}

// quads adds the page. It is at a place of the window, in pixels.
func (p *page) quads(list []render.Quad, at image.Rectangle) []render.Quad {
	p.mu.Lock()
	defer p.mu.Unlock()
	list = append(list, render.Quad{Color: p.back, At: at})
	byLayer := map[int][]*tile{}
	for ref, t := range p.tiles {
		byLayer[ref.Layer] = append(byLayer[ref.Layer], t)
	}
	px := func(css float64) int { return int(math.Floor(css*p.scale + 0.5)) }
	for _, l := range p.layers {
		dx, dy := -p.x, -p.y
		switch l.Kind {
		case browser.DocumentLayer:
			dy += float64(l.TileY) / p.scale
		case browser.FixedLayer:
			dx, dy = 0, 0
		case browser.StickyLayer:
			x, y := l.Sticky.Offset(p.x, p.y)
			dx, dy = dx+x, dy+y
		case browser.CanvasLayer:
			if l.Fixed {
				dx, dy = 0, 0
			}
		}
		tiles := byLayer[l.ID]
		// The order does not matter for the picture, but it must not change.
		for i := range tiles {
			for j := i; j > 0 && tiles[j].n < tiles[j-1].n; j-- {
				tiles[j], tiles[j-1] = tiles[j-1], tiles[j]
			}
		}
		for _, t := range tiles {
			if t.t == nil {
				continue
			}
			x, y := t.x+dx, t.y+dy
			q := render.Plain(t.t, image.Pt(px(x), px(y)).Add(at.Min))
			if t.w != 0 {
				q.At = image.Rect(px(x), px(y), max(px(x)+1, px(x+t.w)), max(px(y)+1, px(y+t.h))).Add(at.Min)
			}
			if q, ok := cut(q, at); ok {
				list = append(list, q)
			}
		}
	}
	return list
}

// cut leaves out what is not in the area of the page.
func cut(q render.Quad, area image.Rectangle) (render.Quad, bool) {
	r := q.At.Intersect(area)
	if r.Empty() {
		return q, false
	}
	if r != q.At {
		fx, fy := q.SW/float64(q.At.Dx()), q.SH/float64(q.At.Dy())
		q.SX += float64(r.Min.X-q.At.Min.X) * fx
		q.SY += float64(r.Min.Y-q.At.Min.Y) * fy
		q.SW, q.SH = float64(r.Dx())*fx, float64(r.Dy())*fy
		q.At = r
	}
	return q, true
}

// scroll moves the page, unless something in it takes the wheel. It returns
// what to tell the engine.
func (p *page) scroll(x, y, dx, dy float64, tab *engine.Tab) {
	p.mu.Lock()
	inside := false
	for _, s := range p.scroller {
		px, py := x+p.x, y+p.y
		if s.Fixed {
			px, py = x, y
		}
		r := s.Rect
		if px >= r.X && px < r.X+r.W && py >= r.Y && py < r.Y+r.H && (s.X && dx != 0 || s.Y && dy != 0) {
			inside = true
		}
	}
	if inside {
		p.mu.Unlock()
		tab.Wheel(x, y, dx, dy, true)
		return
	}
	if p.frame.UserScrollX {
		p.x += dx
	}
	if p.frame.UserScrollY {
		p.y += dy
	}
	p.clamp()
	p.seq++
	nx, ny, shift, seq := p.x, p.y, p.shift, p.seq
	p.mu.Unlock()
	tab.ScrollTo(nx, ny, shift, seq)
	tab.Wheel(x, y, dx, dy, false)
	p.changed()
}

// bar returns where a scroll bar would be, as parts of the height.
func (p *page) bar() (from, to float64, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := &p.frame
	if f.Height <= f.ViewportHeight+1 || !f.UserScrollY {
		return 0, 0, false
	}
	return p.y / f.Height, (p.y + f.ViewportHeight) / f.Height, true
}

// What a tab tells and this window has no use for yet.
func (*page) DevToolsMessages([]byte)            {}
func (*page) ShowHighlight(*devtools.Highlight)  {}
func (*page) ShowInspectMode(bool)               {}
func (*page) ShowContextMenu(engine.ContextMenu) {}
