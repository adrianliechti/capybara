// Vnc uses a desktop from a script. Each argument is a step:
//
//	vnc 127.0.0.1:5900 key:super type:foot key:enter wait:2 shot:desktop.png
//
// Steps are move:X,Y click:X,Y right:X,Y double:X,Y down:X,Y up:X,Y
// scroll:X,Y,N key:ctrl+c type:TEXT wait:SECONDS size:WxH shot:FILE and still:N,
// which waits until nothing changes for N seconds. VNC_PASSWORD has the
// password, if there is one.
package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/desktop/output"
)

var keys = map[string]uint32{
	"super": 0xffeb, "ctrl": 0xffe3, "alt": 0xffe9, "shift": 0xffe1, "enter": 0xff0d, "esc": 0xff1b, "tab": 0xff09,
	"backspace": 0xff08, "delete": 0xffff, "up": 0xff52, "down": 0xff54, "left": 0xff51, "right": 0xff53, "space": 0x20,
	"home": 0xff50, "end": 0xff57, "pageup": 0xff55, "pagedown": 0xff56, "f4": 0xffc1, "f5": 0xffc2, "plus": '+', "minus": '-',
}

type client struct {
	conn net.Conn
	r    *bufio.Reader
	mu   sync.Mutex
	m    *image.RGBA
	last time.Time
	n    int
}

func main() {
	raw := flag.Bool("raw", false, "without compression")
	flag.Parse()
	log.SetFlags(0)
	if flag.NArg() < 1 {
		log.Fatal("usage: vnc ADDRESS STEP...")
	}
	c, err := dial(flag.Arg(0), *raw)
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(c.read()) }()
	c.request(false)
	for _, s := range flag.Args()[1:] {
		if err := c.step(s); err != nil {
			log.Fatalf("%s: %v", s, err)
		}
	}
}

func dial(addr string, raw bool) (*client, error) {
	var conn net.Conn
	var err error
	for range 100 {
		if conn, err = net.Dial("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return nil, err
	}
	c := &client{conn: conn, r: bufio.NewReader(conn), last: time.Now()}
	b := make([]byte, 64)
	io.ReadFull(c.r, b[:12])
	conn.Write([]byte("RFB 003.008\n"))
	io.ReadFull(c.r, b[:2])
	conn.Write(b[1:2])
	if b[1] == 2 {
		var challenge [16]byte
		io.ReadFull(c.r, challenge[:])
		conn.Write(output.Answer(os.Getenv("VNC_PASSWORD"), challenge))
	}
	io.ReadFull(c.r, b[:4])
	conn.Write([]byte{1})
	if _, err := io.ReadFull(c.r, b[:24]); err != nil {
		return nil, err
	}
	w, h := binary.BigEndian.Uint16(b), binary.BigEndian.Uint16(b[2:])
	io.CopyN(io.Discard, c.r, int64(binary.BigEndian.Uint32(b[20:])))
	c.m = image.NewRGBA(image.Rect(0, 0, int(w), int(h)))
	list := []int32{-223, -308, 0}
	if !raw {
		list = append([]int32{16}, list...)
	}
	b = []byte{2, 0, 0, byte(len(list))}
	for _, e := range list {
		b = binary.BigEndian.AppendUint32(b, uint32(e))
	}
	conn.Write(b)
	return c, nil
}

func (c *client) request(more bool) {
	b := []byte{3, 0}
	if more {
		b[1] = 1
	}
	c.mu.Lock()
	w, h := c.m.Rect.Dx(), c.m.Rect.Dy()
	c.mu.Unlock()
	for _, v := range []int{0, 0, w, h} {
		b = binary.BigEndian.AppendUint16(b, uint16(v))
	}
	c.conn.Write(b)
}

func (c *client) read() error {
	var z io.Reader
	var zbuf bytes.Buffer
	for {
		var b [16]byte
		if _, err := io.ReadFull(c.r, b[:4]); err != nil {
			return err
		}
		if b[0] != 0 {
			return fmt.Errorf("message %d", b[0])
		}
		for range binary.BigEndian.Uint16(b[2:]) {
			if _, err := io.ReadFull(c.r, b[:12]); err != nil {
				return err
			}
			u := func(i int) int { return int(binary.BigEndian.Uint16(b[i:])) }
			r := image.Rect(u(0), u(2), u(0)+u(4), u(2)+u(6))
			enc := int32(binary.BigEndian.Uint32(b[8:]))
			switch enc {
			case -223, -308:
				if enc == -308 {
					var n [4]byte
					io.ReadFull(c.r, n[:])
					io.CopyN(io.Discard, c.r, 16*int64(n[0]))
				}
				if r.Dx() != c.m.Rect.Dx() || r.Dy() != c.m.Rect.Dy() {
					c.mu.Lock()
					c.m = image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
					c.mu.Unlock()
				}
			case 0:
				p := make([]byte, 4*r.Dx()*r.Dy())
				if _, err := io.ReadFull(c.r, p); err != nil {
					return err
				}
				c.mu.Lock()
				for y := r.Min.Y; y < r.Max.Y; y++ {
					for x := r.Min.X; x < r.Max.X; x++ {
						c.m.SetRGBA(x, y, color.RGBA{p[2], p[1], p[0], 255})
						p = p[4:]
					}
				}
				c.mu.Unlock()
			case 16:
				if _, err := io.ReadFull(c.r, b[:4]); err != nil {
					return err
				}
				if _, err := io.CopyN(&zbuf, c.r, int64(binary.BigEndian.Uint32(b[:]))); err != nil {
					return err
				}
				if z == nil {
					var err error
					if z, err = zlib.NewReader(&zbuf); err != nil {
						return err
					}
				}
				c.mu.Lock()
				err := zrle(z, c.m, r)
				c.mu.Unlock()
				if err != nil {
					return err
				}
			default:
				return fmt.Errorf("encoding %d", enc)
			}
		}
		c.mu.Lock()
		c.last = time.Now()
		c.n++
		c.mu.Unlock()
		c.request(true)
	}
}

func zrle(z io.Reader, m *image.RGBA, r image.Rectangle) error {
	var err error
	get := func(n int) []byte {
		b := make([]byte, n)
		if _, e := io.ReadFull(z, b); e != nil && err == nil {
			err = e
		}
		return b
	}
	col := func(b []byte) color.RGBA { return color.RGBA{b[2], b[1], b[0], 255} }
	for y := r.Min.Y; y < r.Max.Y; y += 64 {
		for x := r.Min.X; x < r.Max.X; x += 64 {
			t := image.Rect(x, y, x+64, y+64).Intersect(r)
			kind := int(get(1)[0])
			if err != nil {
				return err
			}
			var colors []color.RGBA
			if kind > 16 {
				return fmt.Errorf("tile %d", kind)
			}
			for range kind {
				colors = append(colors, col(get(3)))
			}
			for py := t.Min.Y; py < t.Max.Y; py++ {
				switch {
				case kind == 0:
					row := get(3 * t.Dx())
					for i := range t.Dx() {
						m.SetRGBA(t.Min.X+i, py, col(row[3*i:]))
					}
				case kind == 1:
					for i := range t.Dx() {
						m.SetRGBA(t.Min.X+i, py, colors[0])
					}
				default:
					size := 1
					if kind > 4 {
						size = 4
					} else if kind > 2 {
						size = 2
					}
					row := get((t.Dx()*size + 7) / 8)
					for i := range t.Dx() {
						v := row[i*size/8] >> (8 - size - i*size%8) & (1<<size - 1)
						if int(v) >= kind {
							return fmt.Errorf("color %d of %d", v, kind)
						}
						m.SetRGBA(t.Min.X+i, py, colors[v])
					}
				}
			}
		}
	}
	return err
}

func (c *client) key(sym uint32, down bool) {
	b := []byte{4, 0, 0, 0}
	if down {
		b[1] = 1
	}
	c.conn.Write(binary.BigEndian.AppendUint32(b, sym))
}

func (c *client) pointer(mask byte, x, y int) {
	b := []byte{5, mask}
	b = binary.BigEndian.AppendUint16(b, uint16(x))
	c.conn.Write(binary.BigEndian.AppendUint16(b, uint16(y)))
	time.Sleep(30 * time.Millisecond)
}

func (c *client) step(s string) error {
	what, arg, _ := strings.Cut(s, ":")
	var x, y int
	fmt.Sscanf(arg, "%d,%d", &x, &y)
	switch what {
	case "move":
		c.pointer(0, x, y)
	case "click":
		c.pointer(0, x, y)
		c.pointer(1, x, y)
		c.pointer(0, x, y)
	case "right":
		c.pointer(4, x, y)
		c.pointer(0, x, y)
	case "double":
		for range 2 {
			c.pointer(1, x, y)
			c.pointer(0, x, y)
		}
	case "down":
		c.pointer(1, x, y)
	case "up":
		c.pointer(0, x, y)
	case "scroll": // scroll:X,Y,N
		n := 0
		fmt.Sscanf(arg, "%d,%d,%d", &x, &y, &n)
		b := byte(16)
		if n < 0 {
			b, n = 8, -n
		}
		for range n {
			c.pointer(b, x, y)
			c.pointer(0, x, y)
		}
	case "key":
		var held []uint32
		for k := range strings.SplitSeq(arg, "+") {
			sym, ok := keys[k]
			if !ok && len(k) == 1 {
				sym = uint32(k[0])
			}
			if sym == 0 {
				return fmt.Errorf("no key %q", k)
			}
			c.key(sym, true)
			held = append(held, sym)
		}
		for i := len(held) - 1; i >= 0; i-- {
			c.key(held[i], false)
		}
		time.Sleep(50 * time.Millisecond)
	case "type":
		for _, r := range arg {
			sym := uint32(r)
			if r > 255 {
				sym |= 1 << 24
			}
			c.key(sym, true)
			c.key(sym, false)
			time.Sleep(15 * time.Millisecond)
		}
	case "wait":
		f, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			return err
		}
		time.Sleep(time.Duration(f * float64(time.Second)))
	case "still":
		f, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			return err
		}
		for {
			c.mu.Lock()
			d := time.Since(c.last)
			c.mu.Unlock()
			if d > time.Duration(f*float64(time.Second)) {
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
	case "size":
		var w, h int
		fmt.Sscanf(arg, "%dx%d", &w, &h)
		b := []byte{251, 0}
		b = binary.BigEndian.AppendUint16(b, uint16(w))
		b = binary.BigEndian.AppendUint16(b, uint16(h))
		b = append(b, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0)
		b = binary.BigEndian.AppendUint16(b, uint16(w))
		b = binary.BigEndian.AppendUint16(b, uint16(h))
		c.conn.Write(append(b, 0, 0, 0, 0))
	case "shot":
		f, err := os.Create(arg)
		if err != nil {
			return err
		}
		c.mu.Lock()
		err = png.Encode(f, c.m)
		log.Printf("%s: %v after %d updates", arg, c.m.Rect.Size(), c.n)
		c.mu.Unlock()
		if err != nil {
			return err
		}
		return f.Close()
	default:
		return fmt.Errorf("unknown step")
	}
	return nil
}
