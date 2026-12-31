package output

import (
	"errors"
	"fmt"
	"image"
	"os"
	"runtime"
	"unsafe"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/internal/device"
	"github.com/adrianliechti/capybara/desktop/render"
)

// DRM is the screen of the machine, through the kernel's own interface
// (/dev/dri/card0). A picture in ordinary memory goes to buffers that every
// driver of a display has. One in the memory of its GPU stays where it is.
type DRM struct {
	f         *os.File
	mode      drmMode
	connector uint32
	crtc      uint32
	shows     bool    // the screen is ours
	before    drmCRTC // what it had
	buffers   []*drmBuffer
	next      int
	stale     [2][]image.Rectangle // what each buffer lacks
	copies    bool                 // the driver copies parts of one buffer
	fbs       map[*render.Buffer]uint32
}

type drmBuffer struct {
	id, handle, pitch uint32
	data              []byte
}

type (
	drmMode struct {
		clock                                     uint32
		width, syncStart, syncEnd, total, skew    uint16
		height, vSyncStart, vSyncEnd, vTotal, dbl uint16
		refresh, flags, kind                      uint32
		name                                      [32]byte
	}
	drmResources struct {
		fbs, crtcs, connectors, encoders            uint64
		fbCount, crtcCount, connectorCount, encoder uint32
		minWidth, maxWidth, minHeight, maxHeight    uint32
	}
	drmConnector struct {
		encoders, modes, props, values        uint64
		modeCount, propCount, encoderCount    uint32
		encoder, id, kind, number, connection uint32
		widthMM, heightMM, subpixel, _pad     uint32
	}
	drmEncoder struct{ id, kind, crtc, crtcs, clones uint32 }
	drmCRTC    struct {
		connectors                        uint64
		count, id, fb, x, y, gamma, valid uint32
		mode                              drmMode
	}
	drmDumb struct {
		height, width, bpp, flags, handle, pitch uint32
		size                                     uint64
	}
	drmMap struct {
		handle, _pad uint32
		offset       uint64
	}
	drmFB   struct{ id, width, height, pitch, bpp, depth, handle uint32 }
	drmFlip struct {
		crtc, fb, flags, reserved uint32
		tag                       uint64
	}
	drmDirty struct {
		fb, flags, color, count uint32
		clips                   uint64
	}
	drmClip struct{ x1, y1, x2, y2 uint16 }
)

const (
	drmDropMaster   = 0x641f
	drmGetResources = 0xc04064a0
	drmGetCRTC      = 0xc06864a1
	drmSetCRTC      = 0xc06864a2
	drmGetEncoder   = 0xc01464a6
	drmGetConnector = 0xc05064a7
	drmAddFB        = 0xc01c64ae
	drmPageFlip     = 0xc01864b0
	drmDirtyFB      = 0xc01864b1
	drmCreateDumb   = 0xc02064b2
	drmMapDumb      = 0xc01064b3
)

// NewDRM opens the first card with a display. The first picture takes it over.
func NewDRM() (*DRM, error) {
	var last error = errors.New("no display")
	for i := range 8 {
		f, err := os.OpenFile(fmt.Sprintf("/dev/dri/card%d", i), os.O_RDWR, 0)
		if errors.Is(err, os.ErrNotExist) {
			if i == 0 {
				last = err
			}
			continue
		}
		if err != nil {
			last = err
			continue
		}
		d := &DRM{f: f}
		if err = d.start(); err == nil {
			return d, nil
		}
		last = fmt.Errorf("%s: %w", f.Name(), err)
		f.Close()
	}
	return nil, last
}

func (d *DRM) start() error {
	var r drmResources
	if err := device.Call(d.f, drmGetResources, unsafe.Pointer(&r)); err != nil {
		return err
	}
	crtcs, connectors := make([]uint32, r.crtcCount), make([]uint32, r.connectorCount)
	r = drmResources{crtcs: device.Address(crtcs), connectors: device.Address(connectors), crtcCount: r.crtcCount, connectorCount: r.connectorCount}
	if err := device.Call(d.f, drmGetResources, unsafe.Pointer(&r)); err != nil {
		return err
	}
	runtime.KeepAlive(crtcs)
	for _, id := range connectors {
		if d.choose(id, crtcs) {
			return nil
		}
	}
	return errors.New("no display is connected")
}

// choose takes a connector if it has a display and a way to it.
func (d *DRM) choose(id uint32, crtcs []uint32) bool {
	c := drmConnector{id: id}
	if device.Call(d.f, drmGetConnector, unsafe.Pointer(&c)) != nil || c.connection != 1 || c.modeCount == 0 {
		return false
	}
	modes, encoders := make([]drmMode, c.modeCount), make([]uint32, c.encoderCount)
	c = drmConnector{id: id, modes: device.Address(modes), modeCount: c.modeCount, encoders: device.Address(encoders), encoderCount: c.encoderCount}
	if device.Call(d.f, drmGetConnector, unsafe.Pointer(&c)) != nil {
		return false
	}
	runtime.KeepAlive(modes)
	d.connector, d.mode = id, modes[0]
	for _, m := range modes {
		if m.kind&8 != 0 { // preferred
			d.mode = m
			break
		}
	}
	for _, id := range append([]uint32{c.encoder}, encoders...) {
		e := drmEncoder{id: id}
		if id == 0 || device.Call(d.f, drmGetEncoder, unsafe.Pointer(&e)) != nil {
			continue
		}
		if e.crtc != 0 {
			d.crtc = e.crtc
			return true
		}
		for i, crtc := range crtcs {
			if e.crtcs>>i&1 != 0 {
				d.crtc = crtc
				return true
			}
		}
	}
	return false
}

// begin replaces what the display has shown so far with the first picture.
func (d *DRM) begin(m *canvas.Image) error {
	all := []image.Rectangle{image.Rect(0, 0, int(d.mode.width), int(d.mode.height))}
	if err := d.add(); err != nil {
		return err
	}
	d.buffers[0].copy(m, all)
	if err := d.take(d.buffers[0].id); err != nil {
		return err
	}
	// Drivers that copy the picture anyway want to know what has changed.
	// Others show the memory itself, and two of them take turns.
	d.copies = d.dirty(all) == nil
	if !d.copies {
		if err := d.add(); err != nil {
			return err
		}
		d.next, d.stale[1] = 1, all
	}
	return nil
}

// take makes the display ours.
func (d *DRM) take(fb uint32) error {
	before := drmCRTC{id: d.crtc}
	device.Call(d.f, drmGetCRTC, unsafe.Pointer(&before))
	connector := []uint32{d.connector}
	set := drmCRTC{connectors: device.Address(connector), count: 1, id: d.crtc, fb: fb, valid: 1, mode: d.mode}
	if err := device.Call(d.f, drmSetCRTC, unsafe.Pointer(&set)); err != nil {
		return err
	}
	runtime.KeepAlive(connector)
	d.before, d.shows = before, true
	return nil
}

// flip shows a buffer from the next picture of the display on.
func (d *DRM) flip(fb uint32) error {
	flip := drmFlip{crtc: d.crtc, fb: fb, flags: 1}
	if err := device.Call(d.f, drmPageFlip, unsafe.Pointer(&flip)); err != nil {
		return err
	}
	var event [256]byte
	_, err := d.f.Read(event[:])
	return err
}

// Card is the device, for a GPU that has a screen.
func (d *DRM) Card() *os.File { return d.f }

func (d *DRM) ShowBuffer(b *render.Buffer) (bool, error) {
	if b.Card != d.f {
		return false, errors.ErrUnsupported
	}
	fb := d.fbs[b]
	if fb == 0 {
		arg := drmFB{width: uint32(b.W), height: uint32(b.H), pitch: b.Pitch, bpp: 32, depth: 24, handle: b.Handle}
		if err := device.Call(d.f, drmAddFB, unsafe.Pointer(&arg)); err != nil {
			return false, err
		}
		fb = arg.id
		if d.fbs == nil {
			d.fbs = map[*render.Buffer]uint32{}
		}
		d.fbs[b] = fb
	}
	if !d.shows {
		return false, d.take(fb)
	}
	return true, d.flip(fb)
}

func (d *DRM) add() error {
	w, h := uint32(d.mode.width), uint32(d.mode.height)
	dumb := drmDumb{width: w, height: h, bpp: 32}
	if err := device.Call(d.f, drmCreateDumb, unsafe.Pointer(&dumb)); err != nil {
		return err
	}
	fb := drmFB{width: w, height: h, pitch: dumb.pitch, bpp: 32, depth: 24, handle: dumb.handle}
	if err := device.Call(d.f, drmAddFB, unsafe.Pointer(&fb)); err != nil {
		return err
	}
	at := drmMap{handle: dumb.handle}
	if err := device.Call(d.f, drmMapDumb, unsafe.Pointer(&at)); err != nil {
		return err
	}
	b := &drmBuffer{id: fb.id, handle: dumb.handle, pitch: dumb.pitch}
	var err error
	b.data, err = device.Map(d.f, at.offset, int(dumb.size))
	d.buffers = append(d.buffers, b)
	return err
}

func (d *DRM) dirty(changed []image.Rectangle) error {
	clips := make([]drmClip, 0, len(changed))
	for _, r := range changed {
		clips = append(clips, drmClip{uint16(r.Min.X), uint16(r.Min.Y), uint16(r.Max.X), uint16(r.Max.Y)})
	}
	arg := drmDirty{fb: d.buffers[0].id, count: uint32(len(clips)), clips: device.Address(clips)}
	err := device.Call(d.f, drmDirtyFB, unsafe.Pointer(&arg))
	runtime.KeepAlive(clips)
	return err
}

func (d *DRM) Size() (int, int) { return int(d.mode.width), int(d.mode.height) }

func (d *DRM) Show(m *canvas.Image, changed []image.Rectangle) (bool, error) {
	if len(changed) == 0 {
		return false, nil
	}
	if !d.shows {
		return false, d.begin(m)
	}
	if d.copies {
		d.buffers[0].copy(m, changed)
		return false, d.dirty(changed)
	}
	// This buffer also lacks what the other one got last time.
	b := d.buffers[d.next]
	b.copy(m, d.stale[d.next])
	b.copy(m, changed)
	d.stale[d.next] = nil
	d.next ^= 1
	d.stale[d.next] = append(d.stale[d.next][:0], changed...)
	return true, d.flip(b.id)
}

func (b *drmBuffer) copy(m *canvas.Image, changed []image.Rectangle) {
	for _, r := range changed {
		r = r.Intersect(m.Bounds())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			src := m.Pix[y*m.Stride+r.Min.X : y*m.Stride+r.Max.X]
			if len(src) == 0 {
				continue
			}
			to := y*int(b.pitch) + 4*r.Min.X
			copy(b.data[to:], unsafe.Slice((*byte)(unsafe.Pointer(&src[0])), 4*len(src)))
		}
	}
}

func (d *DRM) Close() error {
	if d.before.valid != 0 && d.before.fb != 0 {
		connector := []uint32{d.connector}
		d.before.connectors, d.before.count = device.Address(connector), 1
		device.Call(d.f, drmSetCRTC, unsafe.Pointer(&d.before))
		runtime.KeepAlive(connector)
	}
	device.Call(d.f, drmDropMaster, nil)
	return d.f.Close()
}
