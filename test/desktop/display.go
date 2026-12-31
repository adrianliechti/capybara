package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const (
	getResources = 0xc04064a0
	getCRTC      = 0xc06864a1
	setCRTC      = 0xc06864a2
	getEncoder   = 0xc01464a6
	getConnector = 0xc05064a7
	addFB        = 0xc01c64ae
	addFB2       = 0xc06864b8
	removeFB     = 0xc00464af
	pageFlip     = 0xc01864b0
	dirtyFB      = 0xc01864b1
	createDumb   = 0xc02064b2
	mapDumb      = 0xc01064b3
	destroyDumb  = 0xc00464b4
)

func pointer[T any](v *T) uintptr { return uintptr(unsafe.Pointer(v)) }

type card struct {
	*os.File
	width, height, pitch uint32
	mode                 [17]uint32
	connector, crtc      uint32
}

// buffer makes a picture and returns its number, its pixels and its handle.
func (c *card) buffer(newer bool) (uint32, []uint32, uint32) {
	dumb := [8]uint32{0: c.height, 1: c.width, 2: 32}
	require(ioctl(c.File, createDumb, pointer(&dumb)) == 0, "CREATE_DUMB")
	handle, size := dumb[4], uint64(dumb[6])|uint64(dumb[7])<<32
	c.pitch = dumb[5]
	require(c.pitch >= 4*c.width && size >= uint64(c.pitch)*uint64(c.height), "dumb buffer", dumb)
	at := [2]uint64{uint64(handle)}
	require(ioctl(c.File, mapDumb, pointer(&at)) == 0, "MAP_DUMB")
	b, err := syscall.Mmap(int(c.Fd()), int64(at[1]), int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	var fb [26]uint32
	if newer {
		fb = [26]uint32{1: c.width, 2: c.height, 3: 0x34325258, 5: handle, 9: c.pitch}
		require(ioctl(c.File, addFB2, pointer(&fb)) == 0, "ADDFB2")
	} else {
		fb = [26]uint32{1: c.width, 2: c.height, 3: c.pitch, 4: 32, 5: 24, 6: handle}
		require(ioctl(c.File, addFB, pointer(&fb)) == 0, "ADDFB")
	}
	return fb[0], unsafe.Slice((*uint32)(unsafe.Pointer(&b[0])), len(b)/4), handle
}

func (c *card) fill(pix []uint32, x, y, w, h, color uint32) {
	for i := y; i < y+h; i++ {
		for j := x; j < x+w; j++ {
			pix[i*c.pitch/4+j] = color
		}
	}
}

func (c *card) flip(fb uint32, tag uint64) syscall.Errno {
	arg := [6]uint32{c.crtc, fb, 1, 0, uint32(tag), uint32(tag >> 32)}
	return ioctl(c.File, pageFlip, pointer(&arg))
}

// flipped waits until the display has a picture.
func (c *card) flipped(tag uint64) {
	var event [32]byte
	check(c.SetReadDeadline(time.Now().Add(5 * time.Second)))
	n, err := c.Read(event[:])
	check(err)
	require(n == 32 && binary.LittleEndian.Uint32(event[:]) == 2 && binary.LittleEndian.Uint64(event[8:]) == tag, "event", tag, event[:n])
}

func display() {
	f, err := os.OpenFile("/dev/dri/card0", os.O_RDWR, 0)
	check(err)
	st, err := f.Stat()
	require(err == nil && st.Sys().(*syscall.Stat_t).Rdev == 226<<8, "card number", st, err)
	c := &card{File: f}
	var crtc, connector, encoder uint32
	var r [8]uint64
	require(ioctl(f, getResources, pointer(&r)) == 0, "GETRESOURCES")
	counts := (*[8]uint32)(unsafe.Pointer(&r[4]))
	require(*counts == [8]uint32{0, 1, 1, 1, 1, 8192, 1, 8192}, "resources", *counts)
	r[1], r[2], r[3] = uint64(pointer(&crtc)), uint64(pointer(&connector)), uint64(pointer(&encoder))
	require(ioctl(f, getResources, pointer(&r)) == 0 && crtc != 0 && connector != 0 && encoder != 0, "resource numbers")
	c.crtc, c.connector = crtc, connector
	enc := [5]uint32{encoder}
	require(ioctl(f, getEncoder, pointer(&enc)) == 0 && enc[2] == crtc && enc[3] == 1, "encoder", enc)
	con := [10]uint64{1: uint64(pointer(&c.mode))}
	words := (*[20]uint32)(unsafe.Pointer(&con))
	words[8], words[12] = 1, connector
	require(ioctl(f, getConnector, pointer(&con)) == 0 && words[15] == 1 && words[8] == 1, "connector", *words)
	c.width, c.height = c.mode[1]&0xffff, c.mode[3]>>16
	require(c.width == 800 && c.height == 600 && c.mode[6] == 60, "mode", c.mode)

	first, pix, _ := c.buffer(false)
	second, back, handle := c.buffer(true)
	require(c.flip(first, 0) == syscall.EBUSY, "flip without a mode")
	const red, green, blue, white = 0xff0000, 0x00ff00, 0x0000ff, 0xffffff
	w, h := c.width/2, c.height/2
	c.fill(pix, 0, 0, w, h, red)
	c.fill(pix, w, 0, w, h, green)
	c.fill(pix, 0, h, w, h, blue)
	c.fill(pix, w, h, w, h, white)

	keys, err := os.OpenFile("/dev/input/event0", os.O_RDWR, 0)
	check(err)
	tablet, err := os.OpenFile("/dev/input/event2", os.O_RDWR, 0)
	check(err)
	_, err = os.Open("/dev/input/event3")
	require(errors.Is(err, os.ErrNotExist), "a fourth device:", err)

	set := [13]uint64{0: uint64(pointer(&connector))}
	sw := (*[26]uint32)(unsafe.Pointer(&set))
	sw[2], sw[3], sw[4], sw[8] = 1, crtc, first, 1
	copy(sw[9:], c.mode[:])
	sw[10]--
	require(ioctl(f, setCRTC, pointer(&set)) == syscall.EINVAL, "another mode")
	sw[10]++
	require(ioctl(f, setCRTC, pointer(&set)) == 0, "SETCRTC")
	get := [13]uint64{}
	gw := (*[26]uint32)(unsafe.Pointer(&get))
	gw[3] = crtc
	require(ioctl(f, getCRTC, pointer(&get)) == 0 && gw[4] == first && gw[8] == 1 && gw[10] == c.mode[1], "GETCRTC", *gw)

	other, err := os.OpenFile("/dev/dri/card0", os.O_RDWR, 0)
	check(err)
	require(ioctl(other, 0x641e, 0) == syscall.EBUSY, "a second master")
	require(ioctl(other, pageFlip, pointer(&[6]uint32{crtc, first})) == syscall.EACCES, "flip of another program")
	check(other.Close())
	fmt.Println("four colors")

	// The test types a and presses the button of a tablet.
	for _, want := range [][3]int32{{1, 30, 1}, {0, 0, 0}, {1, 30, 0}, {0, 0, 0}} {
		require(next(keys) == want, "key", want)
	}
	var axis [6]int32
	require(ioctl(tablet, 0x80184540, pointer(&axis)) == 0 && axis[2] == 32767, "axis", axis)
	x := axis[0] // which only changes are told of
	require(ioctl(tablet, 0x80184541, pointer(&axis)) == 0, "axis", axis)
	y := axis[0]
	for done := false; !done; {
		switch e := next(tablet); {
		case e[0] == 3 && e[1] == 0:
			x = e[2]
		case e[0] == 3 && e[1] == 1:
			y = e[2]
		case e[0] == 1:
			require(e == [3]int32{1, 0x110, 1}, "button", e)
			done = true
		}
	}
	var down [96]byte
	require(next(tablet) == [3]int32{}, "end of the button")
	require(ioctl(tablet, 0x80604518, pointer(&down)) == 0 && down[0x22] == 1, "state of the buttons", down)
	fmt.Println("pressed at", x, y)

	// Only a part of the picture changes, and only what is told is shown.
	c.fill(pix, 100, 100, 50, 50, white)
	c.fill(pix, 100, 400, 50, 50, white)
	clip := [2][4]uint16{{100, 100, 150, 150}, {100, 100, 150, 150}}
	dirty := [3]uint64{0: uint64(first), 1: 1 << 32, 2: uint64(pointer(&clip))}
	require(ioctl(f, dirtyFB, pointer(&dirty)) == 0, "DIRTYFB")
	fmt.Println("one square")
	require(letter(keys) == [3]int32{1, 48, 1}, "b")

	// Pictures alternate at the pace of the display.
	begin := time.Now()
	const flips = 60
	for i := range flips {
		fb := second
		if i&1 != 0 {
			fb = first
		}
		require(c.flip(fb, uint64(i)<<33|7) == 0, "PAGE_FLIP")
		c.flipped(uint64(i)<<33 | 7)
	}
	took := time.Since(begin)
	require(took > 900*time.Millisecond, "60 flips in", took)
	fmt.Println("flips in", took)

	busy := false
	for i := 0; !busy; i++ {
		require(i < 20, "two flips at once")
		require(c.flip(second, 1) == 0, "PAGE_FLIP")
		busy = c.flip(second, 2) == syscall.EBUSY // unless the display was quick
		c.flipped(1)
		if !busy {
			c.flipped(2)
		}
	}

	// A picture keeps its memory without the handle and the mapping.
	c.fill(back, 0, 0, c.width, c.height, blue)
	require(ioctl(f, destroyDumb, pointer(&handle)) == 0, "DESTROY_DUMB")
	check(syscall.Munmap(unsafe.Slice((*byte)(unsafe.Pointer(&back[0])), 4*len(back))))
	require(c.flip(second, 1) == 0, "the last flip")
	fmt.Println("all blue")
	require(letter(keys) == [3]int32{1, 48, 0}, "b up")
	require(letter(keys) == [3]int32{1, 46, 1}, "c")
	require(ioctl(f, removeFB, pointer(&second)) == 0, "RMFB")
	require(c.flip(first, 1) == syscall.EBUSY, "the screen is still ours")
	fmt.Println("display OK")
}

// letter leaves out Ctrl and Alt, with which the console got the screen.
func letter(f *os.File) [3]int32 {
	for {
		if e := next(f); e[0] == 1 && e[1] != 29 && e[1] != 56 {
			return e
		}
	}
}

func next(f *os.File) [3]int32 {
	var b [24]byte
	n, err := f.Read(b[:])
	require(n == 24 && err == nil, "event", n, err)
	at := time.Unix(int64(binary.LittleEndian.Uint64(b[:])), 0)
	require(time.Since(at) < time.Minute && time.Since(at) > -time.Minute, "time of an event", at)
	return [3]int32{int32(binary.LittleEndian.Uint16(b[16:])), int32(binary.LittleEndian.Uint16(b[18:])), int32(binary.LittleEndian.Uint32(b[20:]))}
}
