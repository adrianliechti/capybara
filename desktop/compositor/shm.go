package compositor

import (
	"image"
	"runtime/debug"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// Formats of wl_shm: ARGB and XRGB in this order from the highest byte, and
// both with red and blue swapped, which is what most libraries draw.
const (
	formatARGB = 0
	formatXRGB = 1
	formatABGR = 0x34324241
	formatXBGR = 0x34324258
)

var shmFormats = []uint32{formatARGB, formatXRGB, formatABGR, formatXBGR}

type shm struct{}

func (shm) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0: // create_pool
		id, fd, size := m.Uint(), m.FD(), m.Int()
		if fd < 0 {
			return
		}
		defer unix.Close(fd)
		if size <= 0 {
			c.fail(m.Object, 1, "pool of %d bytes", size)
			return
		}
		data, err := unix.Mmap(fd, 0, int(size), unix.PROT_READ, unix.MAP_SHARED)
		if err != nil {
			c.fail(m.Object, 2, "cannot map the pool: %v", err)
			return
		}
		d, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			unix.Munmap(data)
			c.fail(m.Object, 2, "%v", err)
			return
		}
		p := &pool{fd: d, data: data, refs: 1}
		if !c.add(id, p) {
			p.release()
		}
	case 1:
		c.remove(m.Object)
	}
}

// pool is memory that a client shares.
type pool struct {
	fd   int
	data []byte
	refs int // the object and its buffers
}

func (p *pool) release() {
	if p.refs--; p.refs == 0 {
		unix.Munmap(p.data)
		unix.Close(p.fd)
		p.data = nil
	}
}

func (p *pool) gone(*client) { p.release() }

func (p *pool) request(c *client, m *wire.Message) {
	switch m.Op {
	case 0: // create_buffer
		id := m.Uint()
		b := &buffer{pool: p, id: id, offset: int(m.Int()), w: int(m.Int()), h: int(m.Int()), stride: int(m.Int()), format: m.Uint()}
		switch b.format {
		case formatARGB, formatXRGB, formatABGR, formatXBGR:
		default:
			c.fail(m.Object, 0, "format %#x", b.format)
			return
		}
		if b.w <= 0 || b.h <= 0 || b.w > 1<<15 || b.h > 1<<15 || b.stride < 4*b.w || b.stride&3 != 0 || b.offset < 0 || b.offset&3 != 0 ||
			b.offset+b.stride*b.h > len(p.data) {
			c.fail(m.Object, 1, "buffer of %dx%d at %d", b.w, b.h, b.offset)
			return
		}
		if c.add(id, b) {
			b.c = c
			p.refs++
		}
	case 1: // destroy
		p.release()
		c.remove(m.Object)
	case 2: // resize
		size := int(m.Int())
		if size < len(p.data) {
			c.fail(m.Object, 1, "a pool cannot shrink")
			return
		}
		data, err := unix.Mmap(p.fd, 0, size, unix.PROT_READ, unix.MAP_SHARED)
		if err != nil {
			c.fail(m.Object, 2, "cannot map the pool: %v", err)
			return
		}
		unix.Munmap(p.data)
		p.data = data
	}
}

type buffer struct {
	c                    *client
	pool                 *pool
	id                   uint32
	offset, w, h, stride int
	format               uint32
	destroyed            bool
	held                 int // states that will still read it
}

func (b *buffer) request(c *client, m *wire.Message) { // destroy
	b.gone(c)
	c.remove(b.id)
}

func (b *buffer) gone(*client) {
	b.destroyed = true
	if b.held == 0 {
		b.pool.release()
	}
}

func (b *buffer) hold() { b.held++ }

// forget ends a hold on a buffer that was never committed.
func (b *buffer) forget() {
	if b.held--; b.held == 0 && b.destroyed {
		b.pool.release()
	}
}

// drop gives the buffer back after a copy.
func (b *buffer) drop() {
	b.forget()
	if b.held == 0 && !b.destroyed {
		b.c.send(wire.New(b.id, 0))
	}
}

func (b *buffer) opaque() bool { return b.format == formatXRGB || b.format == formatXBGR }

// load copies a part into a picture. It fails if the client took the memory
// away.
func (b *buffer) load(to *canvas.Image, r image.Rectangle) (ok bool) {
	defer debug.SetPanicOnFault(debug.SetPanicOnFault(true))
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	r = r.Intersect(image.Rect(0, 0, b.w, b.h)).Intersect(to.Bounds())
	if r.Empty() {
		return true
	}
	data := b.pool.data[b.offset : b.offset+b.stride*b.h]
	pix := unsafe.Slice((*uint32)(unsafe.Pointer(&data[0])), len(data)/4)
	var alpha uint32
	if b.opaque() {
		alpha = 0xff << 24
	}
	for y := r.Min.Y; y < r.Max.Y; y++ {
		from := pix[y*b.stride/4+r.Min.X:][:r.Dx()]
		row := to.Row(y, r.Min.X, r.Max.X)
		switch b.format {
		case formatARGB:
			copy(row, from)
		case formatXRGB:
			for i, p := range from {
				row[i] = p | alpha
			}
		default:
			for i, p := range from {
				row[i] = p&0xff00ff00 | p<<16&0xff0000 | p>>16&0xff | alpha
			}
		}
	}
	return true
}
