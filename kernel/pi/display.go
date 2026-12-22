//go:build baremetal

package main

import "unsafe"

// The property mailbox needs a 16-byte aligned buffer in the first GiB.
// Place it at 24 MiB, above the DMA buffers.
func property(req []uint32) bool {
	if mailbox == 0 {
		return false
	}
	const buf = 0x01800000
	const channel = 8
	req[0] = uint32(len(req) * 4)
	for i, v := range req {
		write(buf+uintptr(i*4), v)
	}
	barrier()
	start := read(timer)
	for read(mailbox+0x38)&(1<<31) != 0 {
		if read(timer)-start > 2000000 {
			return false
		}
	}
	write(mailbox+0x20, buf|channel)
	for {
		if read(timer)-start > 2000000 {
			return false
		}
		if read(mailbox+0x18)&(1<<30) == 0 && read(mailbox)&0x3fffffff == buf|channel {
			break
		}
	}
	barrier()
	for i := range req {
		req[i] = read(buf + uintptr(i*4))
	}
	return req[1] == 0x80000000
}

func initDisplay() bool {
	w, h := uint32(960), uint32(540)
	if fixedDisplay {
		// The Pi 5 EEPROM chooses the HDMI mode before the kernel runs.
		mode := [...]uint32{0, 0, 0x40003, 8, 0, 0, 0, 0}
		if property(mode[:]) && mode[5] != 0 && mode[6] != 0 {
			w, h = mode[5], mode[6]
		}
	}
	req := [...]uint32{
		0, 0,
		0x48003, 8, 0, w, h, // physical size
		0x48004, 8, 0, w, h, // virtual size
		0x48009, 8, 0, 0, 0, // viewport offset
		0x48005, 4, 0, 32, // depth
		0x48006, 4, 0, 0, // BGR
		0x48007, 4, 0, 2, // ignore alpha
		0x40001, 8, 0, 4096, 0, // allocate
		0x40008, 4, 0, 0, // pitch
		0,
	}
	if !property(req[:]) || req[10] < req[5] || req[11] < req[6] {
		return false
	}
	w, h = req[5], req[6]
	base, size, stride := req[32]&0x3fffffff, req[33], req[37]
	if w < 640 || w > 3840 || w%2 != 0 || h < 400 || h > 2160 ||
		base < 0x01801000 || base%4 != 0 || size > 0x40000000-base ||
		stride%4 != 0 || stride < 2*w || stride > 16384 ||
		stride*h > size || stride*h > 32<<20 {
		return false
	}
	// Some Pi 5 firmware reports the requested 32 bits but returns a
	// 16-bit pitch. Paint adjacent RGB565 pixels together in that case.
	half = req[20] == 16 || stride < 4*w
	if !half && req[20] != 32 {
		return false
	}
	width, height, pitch = int(w), int(h), int(stride)/4
	pixels = (*[1 << 23]uint32)(unsafe.Pointer(uintptr(base)))
	scale = 2
	for scale < 8 && width >= 460*(scale+2) && height >= 240*(scale+2) {
		scale += 2
	}
	bg, fg = color(0x101923, req[24]), color(0xf1f5f7, req[24])
	accent, muted = color(0x61e5bc, req[24]), color(0xaec4db, req[24])
	clearScreen()
	return true
}

func color(c, order uint32) uint32 {
	if order == 1 {
		c = c&0xff00 | c>>16 | (c&255)<<16
	}
	if half {
		c = (c>>8)&0xf800 | (c>>5)&0x7e0 | (c>>3)&0x1f
		return c | c<<16
	}
	return 0xff000000 | c
}

var pixels *[1 << 23]uint32
var width, height, pitch, scale, x, y int
var bg, fg, accent, muted, ink uint32
var half, escape bool

func fill(left, top, w, h int, c uint32) {
	if half {
		left, w = left/2, w/2
	}
	for row := top; row < top+h; row++ {
		for col := left; col < left+w; col++ {
			pixels[row*pitch+col] = c
		}
	}
}

func clearScreen() {
	fill(0, 0, width, height, bg)
	fill(0, 0, width, 3*scale, accent)
	x, y = 16*scale, 14*scale
	barrier()
}

// Reserve the eighth font row for a cursor. It stays visible while the
// console is waiting for input, including after wrapping or scrolling.
func cursor(visible bool) {
	if pixels == nil {
		return
	}
	c := bg
	if visible {
		c = accent
	}
	fill(x, y+7*scale, 5*scale, scale, c)
}

func screen(b byte) {
	if pixels == nil {
		return
	}
	// The shell's clear command sends ESC [ 2 J followed by ESC [ H.
	if escape {
		if b == 'J' {
			clearScreen()
		}
		escape = b == '[' || b == '2'
		return
	}
	margin, cell, line := 16*scale, 6*scale, 10*scale
	switch b {
	case 0x1b:
		escape = true
		return
	case '\r':
		x = margin
		return
	case '\n':
		x, y = margin, y+line
	case '\b':
		if x >= margin+cell {
			x -= cell
		} else if y >= 14*scale+line {
			for x+2*cell <= width-margin {
				x += cell
			}
			y -= line
		}
		return
	default:
		if b < 32 || b >= 127 {
			return
		}
		if x+cell > width-margin {
			x, y = margin, y+line
		}
	}
	if y+8*scale > height-10*scale {
		for i := 14 * scale * pitch; i < (height-line)*pitch; i++ {
			pixels[i] = pixels[i+line*pitch]
		}
		y -= line
		fill(0, y, width, height-y, bg)
	}
	if b == '\n' {
		return
	}
	fill(x, y, cell, 8*scale, bg)
	for col := 0; col < 5; col++ {
		mask := glyphs[int(b-32)*5+col]
		for row := 0; row < 7; row++ {
			if mask&(1<<row) != 0 {
				fill(x+scale*col, y+scale*row, scale, scale, ink)
			}
		}
	}
	x += cell
}
