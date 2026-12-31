package output

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/des"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"log"
	"math/bits"
	"net"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/render"
)

// VNC is a screen, a keyboard and a pointer over the network. It speaks RFB
// 3.8 (RFC 6143) and can stand beside another screen or alone.
type VNC struct {
	l        net.Listener
	password string
	keys     *keymap.Keymap
	handle   Handler
	fixed    bool // its size is that of another screen

	mu      sync.Mutex
	screen  *canvas.Image // what was shown last
	w, h    int
	clients map[*viewer]bool
}

// NewVNC listens at an address. Without a password, everyone who gets there
// is let in.
func NewVNC(addr, password string, w, h int, keys *keymap.Keymap, handle Handler) (*VNC, error) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	v := &VNC{l: l, password: password, keys: keys, handle: handle, w: w, h: h, screen: canvas.New(w, h), clients: map[*viewer]bool{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go v.serve(c)
		}
	}()
	return v, nil
}

// Follow makes the size that of the pictures shown.
func (v *VNC) Follow() { v.fixed = true }

func (v *VNC) Addr() net.Addr { return v.l.Addr() }

func (v *VNC) Size() (int, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.w, v.h
}

func (v *VNC) Close() error {
	err := v.l.Close()
	v.mu.Lock()
	defer v.mu.Unlock()
	for c := range v.clients {
		c.conn.Close()
	}
	return err
}

func (v *VNC) Show(m *canvas.Image, changed []image.Rectangle) (bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.screen.W != m.W || v.screen.H != m.H {
		v.screen = canvas.New(m.W, m.H)
		changed = []image.Rectangle{m.Bounds()}
		for c := range v.clients {
			c.resized = true
		}
	}
	for _, r := range changed {
		v.screen.Copy(r.Min, m, r)
	}
	for c := range v.clients {
		for _, r := range changed {
			c.dirty = render.Add(c.dirty, r)
		}
		c.wake.Signal()
	}
	return false, nil
}

// Encodings, and what clients tell with them.
const (
	encRaw          = 0
	encZRLE         = 16
	encSize         = -223
	encCursor       = -239
	encKeys         = -258
	encExtendedSize = -308
)

type viewer struct {
	v    *VNC
	conn net.Conn
	r    *bufio.Reader

	// under v.mu
	wake    *sync.Cond
	wanted  bool
	dirty   []image.Rectangle
	resized bool
	closed  bool
	format  format
	enc     map[int32]bool
	greeted bool // it was told what is supported
	reply   int  // of a request for another size, + 1

	state   keymap.State
	pressed map[keymap.Sym]int
	buttons byte

	z    *zlib.Writer
	zbuf bytes.Buffer
}

// format is how a pixel is sent.
type format struct {
	size, depth int // bytes, bits
	big         bool
	max         [3]uint32
	shift       [3]uint
}

var native = format{size: 4, depth: 24, max: [3]uint32{255, 255, 255}, shift: [3]uint{16, 8, 0}}

func (v *VNC) serve(conn net.Conn) {
	defer conn.Close()
	c := &viewer{v: v, conn: conn, r: bufio.NewReader(conn), format: native, pressed: map[keymap.Sym]int{}, enc: map[int32]bool{}}
	c.wake = sync.NewCond(&v.mu)
	c.state.Keymap = v.keys
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	if err := c.greet(); err != nil {
		log.Printf("vnc: %v: %v", conn.RemoteAddr(), err)
		return
	}
	conn.SetDeadline(time.Time{})
	v.mu.Lock()
	v.clients[c] = true
	c.dirty = []image.Rectangle{v.screen.Bounds()}
	v.mu.Unlock()
	done := make(chan struct{})
	go func() {
		c.write()
		conn.Close()
		close(done)
	}()
	c.read()
	v.mu.Lock()
	delete(v.clients, c)
	c.closed = true
	c.wake.Signal()
	v.mu.Unlock()
	conn.Close()
	<-done
	// Nothing stays pressed.
	for _, code := range c.pressed {
		v.handle(Key{code, false})
	}
	c.pointer(0, -1, -1)
}

func (c *viewer) greet() error {
	const version = "RFB 003.008\n"
	if _, err := io.WriteString(c.conn, version); err != nil {
		return err
	}
	var b [16]byte
	if _, err := io.ReadFull(c.r, b[:12]); err != nil {
		return err
	}
	if string(b[:4]) != "RFB " {
		return errors.New("not a viewer")
	}
	old, last := string(b[:11]) < "RFB 003.007", string(b[:11]) >= "RFB 003.008"
	kind := byte(1)
	if c.v.password != "" {
		kind = 2
	}
	if old {
		c.conn.Write([]byte{0, 0, 0, kind})
	} else {
		c.conn.Write([]byte{1, kind})
		if _, err := io.ReadFull(c.r, b[:1]); err != nil {
			return err
		}
		if b[0] != kind {
			return fmt.Errorf("security type %d", b[0])
		}
	}
	if kind == 2 {
		var challenge, answer [16]byte
		rand.Read(challenge[:])
		c.conn.Write(challenge[:])
		if _, err := io.ReadFull(c.r, answer[:]); err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(Answer(c.v.password, challenge), answer[:]) != 1 {
			time.Sleep(time.Second)
			c.conn.Write([]byte{0, 0, 0, 1, 0, 0, 0, 14})
			io.WriteString(c.conn, "wrong password")
			return errors.New("wrong password")
		}
	}
	if kind == 2 || last {
		c.conn.Write([]byte{0, 0, 0, 0})
	}
	if _, err := io.ReadFull(c.r, b[:1]); err != nil { // shared or not
		return err
	}
	c.v.mu.Lock()
	w, h := c.v.screen.W, c.v.screen.H
	c.v.mu.Unlock()
	const name = "Capybara"
	var out []byte
	out = binary.BigEndian.AppendUint16(out, uint16(w))
	out = binary.BigEndian.AppendUint16(out, uint16(h))
	out = append(out, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0)
	out = binary.BigEndian.AppendUint32(out, uint32(len(name)))
	_, err := c.conn.Write(append(out, name...))
	return err
}

// Answer is what a viewer sends for a password. It is the DES of VNC, with
// the bits of the key turned around.
func Answer(password string, challenge [16]byte) []byte {
	var key [8]byte
	copy(key[:], password)
	for i := range key {
		key[i] = bits.Reverse8(key[i])
	}
	d, _ := des.NewCipher(key[:])
	out := make([]byte, 16)
	d.Encrypt(out, challenge[:8])
	d.Encrypt(out[8:], challenge[8:])
	return out
}

func (c *viewer) read() error {
	var b [20]byte
	get := func(n int) bool {
		_, err := io.ReadFull(c.r, b[:n])
		return err == nil
	}
	u16, u32 := binary.BigEndian.Uint16, binary.BigEndian.Uint32
	for {
		if !get(1) {
			return io.EOF
		}
		switch b[0] {
		case 0: // SetPixelFormat
			if !get(19) {
				return io.EOF
			}
			p := b[3:]
			f := format{size: int(p[0]) / 8, depth: int(p[1]), big: p[2] != 0,
				max:   [3]uint32{uint32(u16(p[4:])), uint32(u16(p[6:])), uint32(u16(p[8:]))},
				shift: [3]uint{uint(p[10]), uint(p[11]), uint(p[12])}}
			if p[3] == 0 || f.size != 1 && f.size != 2 && f.size != 4 {
				return errors.New("unsupported pixels")
			}
			c.v.mu.Lock()
			c.format = f
			c.v.mu.Unlock()
		case 2: // SetEncodings
			if !get(3) {
				return io.EOF
			}
			enc := map[int32]bool{}
			for range u16(b[1:]) {
				if !get(4) {
					return io.EOF
				}
				enc[int32(u32(b[:]))] = true
			}
			c.v.mu.Lock()
			c.enc = enc
			c.v.mu.Unlock()
		case 3: // FramebufferUpdateRequest
			if !get(9) {
				return io.EOF
			}
			x, y, w, h := int(u16(b[1:])), int(u16(b[3:])), int(u16(b[5:])), int(u16(b[7:]))
			c.v.mu.Lock()
			if b[0] == 0 {
				c.dirty = render.Add(c.dirty, image.Rect(x, y, x+w, y+h).Intersect(c.v.screen.Bounds()))
			}
			c.wanted = true
			c.wake.Signal()
			c.v.mu.Unlock()
		case 4: // KeyEvent
			if !get(7) {
				return io.EOF
			}
			c.key(keymap.Sym(u32(b[3:])), b[0] != 0)
		case 5: // PointerEvent
			if !get(5) {
				return io.EOF
			}
			c.pointer(b[0], int(u16(b[1:])), int(u16(b[3:])))
		case 6: // ClientCutText
			if !get(7) {
				return io.EOF
			}
			n := int32(u32(b[3:]))
			if n < 0 {
				n = -n
			}
			if _, err := io.CopyN(io.Discard, c.r, int64(n)); err != nil {
				return err
			}
		case 251: // SetDesktopSize
			if !get(7) {
				return io.EOF
			}
			w, h := int(u16(b[1:])), int(u16(b[3:]))
			if _, err := io.CopyN(io.Discard, c.r, 16*int64(b[5])); err != nil {
				return err
			}
			c.v.mu.Lock()
			ok := !c.v.fixed && w >= 320 && h >= 240 && w <= 7680 && h <= 4320
			if ok {
				c.v.w, c.v.h = w, h
			} else {
				c.reply = 2 // prohibited
				c.wake.Signal()
			}
			c.v.mu.Unlock()
			if ok {
				c.v.handle(Resized{})
			}
		case 255: // of QEMU
			if !get(11) {
				return io.EOF
			}
			if b[0] == 0 {
				c.code(int(u32(b[7:])), u16(b[1:]) != 0)
			}
		default:
			return fmt.Errorf("unknown message %d", b[0])
		}
	}
}

func (c *viewer) emit(code int, down bool) {
	c.state.Update(code, down)
	c.v.handle(Key{code, down})
}

// extended are the keys with e0 in front of their old PC number.
var extended = map[int]int{
	0x1c: 96, 0x1d: 97, 0x35: 98, 0x37: 99, 0x38: 100, 0x47: 102, 0x48: 103, 0x49: 104, 0x4b: 105, 0x4d: 106,
	0x4f: 107, 0x50: 108, 0x51: 109, 0x52: 110, 0x53: 111, 0x20: 113, 0x2e: 114, 0x30: 115, 0x5b: 125, 0x5c: 126, 0x5d: 127,
}

// code is a key by its place on the keyboard.
func (c *viewer) code(xt int, down bool) {
	code := xt
	if xt >= 0x80 {
		code = extended[xt&0x7f]
	}
	if code > 0 && code < 128 {
		sym := keymap.Sym(1<<30 | code)
		if down {
			c.pressed[sym] = code
		} else {
			delete(c.pressed, sym)
		}
		c.emit(code, down)
	}
}

// key is a key by what it means at the viewer, whose keymap may be another.
func (c *viewer) key(sym keymap.Sym, down bool) {
	switch sym {
	case 0xffe5, 0xff7f:
		return // the locks are already in what the other keys mean
	case 0xffe7, 0xffe8: // Meta of a Mac is Alt
		sym = 0xffe9
	case 0xfe03, 0xff7e:
		if _, _, ok := c.v.keys.Find(sym); !ok {
			return
		}
	}
	if code, ok := c.pressed[sym]; ok {
		if !down {
			delete(c.pressed, sym)
		}
		c.emit(code, down)
		return
	}
	if !down {
		return
	}
	code, need, ok := c.v.keys.Find(sym)
	if !ok {
		return
	}
	need &^= keymap.Num
	const levels = keymap.Shift | keymap.AltGr
	held := c.state.Held & levels
	fix := sym.Rune() != 0 && held != need && !(held&^need == keymap.Shift && sym.Rune() == ' ')
	var up []int
	if fix {
		for _, k := range c.pressed {
			if m, _ := c.v.keys.Modifier(k); m&levels != 0 && m&need == 0 {
				up = append(up, k)
			}
		}
		for _, k := range up {
			c.v.handle(Key{k, false})
		}
	}
	var extra []int
	if fix && need&keymap.Shift&^held != 0 {
		extra = append(extra, keymap.KeyLeftShift)
	}
	if fix && need&keymap.AltGr&^held != 0 {
		extra = append(extra, keymap.KeyRightAlt)
	}
	for _, k := range extra {
		c.v.handle(Key{k, true})
	}
	c.pressed[sym] = code
	c.emit(code, true)
	if fix {
		// The other modifiers come back with the key already up, so it does
		// not repeat as something else.
		c.v.handle(Key{code, false})
		delete(c.pressed, sym)
	}
	for _, k := range extra {
		c.v.handle(Key{k, false})
	}
	for _, k := range up {
		c.v.handle(Key{k, true})
	}
}

func (c *viewer) pointer(mask byte, x, y int) {
	if x >= 0 {
		c.v.mu.Lock()
		w, h := c.v.screen.W, c.v.screen.H
		c.v.mu.Unlock()
		if w > 0 && h > 0 {
			c.v.handle(Move{(float64(x) + 0.5) / float64(w), (float64(y) + 0.5) / float64(h)})
		}
	}
	changed := mask ^ c.buttons
	c.buttons = mask
	for i, code := range []int{keymap.ButtonLeft, keymap.ButtonMiddle, keymap.ButtonRight} {
		if changed>>i&1 != 0 {
			c.v.handle(Button{code, mask>>i&1 != 0})
		}
	}
	for i, s := range []Scroll{{0, -1}, {0, 1}, {-1, 0}, {1, 0}} {
		if changed&mask>>(3+i)&1 != 0 {
			c.v.handle(s)
		}
	}
}

// write sends pictures when the viewer asked for one and something changed.
func (c *viewer) write() {
	v := c.v
	for {
		v.mu.Lock()
		for !c.closed && !(c.wanted && (len(c.dirty) > 0 || c.resized || !c.greeted || c.reply != 0)) {
			c.wake.Wait()
		}
		if c.closed {
			v.mu.Unlock()
			return
		}
		c.wanted = false
		f, enc, w, h := c.format, c.enc, v.screen.W, v.screen.H
		greeted, resized, reply := c.greeted, c.resized, c.reply
		c.greeted, c.resized, c.reply = true, false, 0
		type area struct {
			r image.Rectangle
			m *canvas.Image
		}
		var areas []area
		for _, r := range c.dirty {
			if r = r.Intersect(v.screen.Bounds()); !r.Empty() {
				m := canvas.New(r.Dx(), r.Dy())
				m.Copy(image.Point{}, v.screen, r)
				areas = append(areas, area{r, m})
			}
		}
		c.dirty = nil
		v.mu.Unlock()

		out := make([]byte, 4, 1<<16)
		n := 0
		head := func(x, y, w, h int, e int32) {
			for _, k := range [4]int{x, y, w, h} {
				out = binary.BigEndian.AppendUint16(out, uint16(k))
			}
			out = binary.BigEndian.AppendUint32(out, uint32(e))
			n++
		}
		if !greeted {
			if enc[encCursor] {
				head(0, 0, 0, 0, encCursor) // the picture has the pointer
			}
			if enc[encKeys] {
				head(0, 0, 0, 0, encKeys)
			}
		}
		if enc[encExtendedSize] && (!greeted || resized || reply != 0) {
			why := 0
			if reply != 0 {
				why = 1
			}
			head(why, max(reply-1, 0), w, h, encExtendedSize)
			out = append(out, 1, 0, 0, 0)
			out = append(out, 0, 0, 0, 0, 0, 0, 0, 0)
			out = binary.BigEndian.AppendUint16(out, uint16(w))
			out = binary.BigEndian.AppendUint16(out, uint16(h))
			out = append(out, 0, 0, 0, 0)
		} else if resized && enc[encSize] {
			head(0, 0, w, h, encSize)
		}
		for _, a := range areas {
			if enc[encZRLE] {
				head(a.r.Min.X, a.r.Min.Y, a.r.Dx(), a.r.Dy(), encZRLE)
				out = c.zrle(out, a.m, &f)
			} else {
				head(a.r.Min.X, a.r.Min.Y, a.r.Dx(), a.r.Dy(), encRaw)
				for _, p := range a.m.Pix {
					out = f.pixel(out, p)
				}
			}
		}
		out[0] = 0 // FramebufferUpdate
		binary.BigEndian.PutUint16(out[2:], uint16(n))
		if _, err := c.conn.Write(out); err != nil {
			return
		}
	}
}

func (f *format) value(p uint32) uint32 {
	if f.max == native.max && f.shift == native.shift {
		return p & 0xffffff
	}
	return (p>>16&255)*f.max[0]/255<<f.shift[0] | (p>>8&255)*f.max[1]/255<<f.shift[1] | (p&255)*f.max[2]/255<<f.shift[2]
}

func (f *format) pixel(b []byte, p uint32) []byte {
	v := f.value(p)
	switch {
	case f.size == 1:
		return append(b, byte(v))
	case f.size == 2 && f.big:
		return binary.BigEndian.AppendUint16(b, uint16(v))
	case f.size == 2:
		return binary.LittleEndian.AppendUint16(b, uint16(v))
	case f.big:
		return binary.BigEndian.AppendUint32(b, v)
	}
	return binary.LittleEndian.AppendUint32(b, v)
}

// short is a pixel without the byte that is never used.
func (f *format) short(b []byte, p uint32) []byte {
	if f.size != 4 || f.depth > 24 {
		return f.pixel(b, p)
	}
	v := f.value(p)
	low := f.shift[0] < 24 && f.shift[1] < 24 && f.shift[2] < 24 && (f.max[0]<<f.shift[0]|f.max[1]<<f.shift[1]|f.max[2]<<f.shift[2])>>24 == 0
	if !low {
		v >>= 8
	}
	if f.big {
		return append(b, byte(v>>16), byte(v>>8), byte(v))
	}
	return append(b, byte(v), byte(v>>8), byte(v>>16))
}

func (c *viewer) zrle(out []byte, m *canvas.Image, f *format) []byte {
	c.zbuf.Reset()
	if c.z == nil {
		c.z, _ = zlib.NewWriterLevel(&c.zbuf, zlib.BestSpeed)
	}
	tile := make([]byte, 0, 64*64*4+64)
	for y := 0; y < m.H; y += 64 {
		for x := 0; x < m.W; x += 64 {
			t := m.Sub(image.Rect(x, y, x+64, y+64))
			tile = f.tile(tile[:0], t)
			c.z.Write(tile)
		}
	}
	c.z.Flush()
	out = binary.BigEndian.AppendUint32(out, uint32(c.zbuf.Len()))
	return append(out, c.zbuf.Bytes()...)
}

func (f *format) tile(b []byte, t *canvas.Image) []byte {
	var colors [16]uint32
	n := 0
	last := ^t.Pix[0]
	for y := 0; y < t.H && n <= len(colors); y++ {
		for _, p := range t.Row(y, 0, t.W) {
			if p == last {
				continue
			}
			last = p
			i := 0
			for i < n && colors[i] != p {
				i++
			}
			if i < n {
				continue
			}
			if n++; n > len(colors) {
				break
			}
			colors[i] = p
		}
	}
	switch {
	case n == 1:
		return f.short(append(b, 1), colors[0])
	case n > len(colors):
		b = append(b, 0)
		for y := range t.H {
			for _, p := range t.Row(y, 0, t.W) {
				b = f.short(b, p)
			}
		}
		return b
	}
	b = append(b, byte(n))
	for _, p := range colors[:n] {
		b = f.short(b, p)
	}
	size := 1
	if n > 4 {
		size = 4
	} else if n > 2 {
		size = 2
	}
	for y := range t.H {
		acc, have := byte(0), 0
		index := 0
		for _, p := range t.Row(y, 0, t.W) {
			for colors[index] != p {
				index = (index + 1) % n
			}
			acc = acc<<size | byte(index)
			if have += size; have == 8 {
				b, acc, have = append(b, acc), 0, 0
			}
		}
		if have > 0 {
			b = append(b, acc<<(8-have))
		}
	}
	return b
}
