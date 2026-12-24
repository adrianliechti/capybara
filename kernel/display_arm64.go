//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/terminal"
)

// The HDMI console of a Raspberry Pi. The firmware chooses the mode. Reading
// its memory back is slow, so text lives in a grid of characters, and only
// those that changed are drawn, a few times each second.
var (
	screen terminal.Screen
	pixels displayPixels
)

type displayPixels struct {
	base          uintptr
	pitch         int // bytes
	scale         int
	left, top     int
	half, swapped bool
	next          uint64                                      // time of the next update
	cells         [terminal.MaxRows][terminal.MaxColumns]byte // on the display
}

func initDisplay() bool {
	width, height := uint32(1280), uint32(720)
	if mode := [2]uint32{}; property(0x40003, mode[:]) && mode[0] >= 640 && mode[1] >= 400 {
		width, height = mode[0], mode[1]
	}
	message := [...]uint32{
		0, 0,
		0x48003, 8, 0, width, height, // physical size
		0x48004, 8, 0, width, height, // virtual size
		0x48009, 8, 0, 0, 0, // offset
		0x48005, 4, 0, 32, // depth
		0x48006, 4, 0, 0, // BGR
		0x48007, 4, 0, 2, // ignore alpha
		0x40001, 8, 0, 4096, 0, // allocate
		0x40008, 4, 0, 0, // pitch
		0,
	}
	if !properties(message[:]) {
		return false
	}
	width, height = message[5], message[6]
	base, size, pitch := uint64(message[32]&0x3fffffff), uint64(message[33]), uint64(message[37])
	if width < 640 || width > 4096 || height < 400 || height > 2160 || base < piLow || base+size > 1<<30 ||
		pitch < 2*uint64(width) || pitch*uint64(height) > size {
		return false
	}
	p := &pixels
	// Some firmware reports 32 bits but has a pitch for 16.
	p.half = message[20] == 16 || pitch < 4*uint64(width)
	p.swapped = message[24] == 1
	p.pitch = int(pitch)
	p.scale = max(1, int(width)/(terminal.CellWidth*100))
	columns := (int(width) - 4*p.scale) / (terminal.CellWidth * p.scale)
	rows := (int(height) - 4*p.scale) / (terminal.CellHeight * p.scale)
	screen.Init(columns, rows)
	p.left = (int(width) - screen.Columns*terminal.CellWidth*p.scale) / 2
	p.top = (int(height) - screen.Rows*terminal.CellHeight*p.scale) / 2
	mapUncached(base, size)
	p.base = direct(uintptr(base))
	background := p.color(false)
	for at := uintptr(0); at < uintptr(pitch)*uintptr(height); at += 4 {
		*(*uint32)(unsafe.Pointer(p.base + at)) = background
	}
	return true
}

func (p *displayPixels) color(ink bool) uint32 {
	c := uint32(0x101923)
	if ink {
		c = 0xe6ecf0
	}
	if p.swapped {
		c = c&0xff00 | c>>16 | c&255<<16
	}
	if p.half {
		c = c>>8&0xf800 | c>>5&0x7e0 | c>>3&0x1f
		return c | c<<16
	}
	return 0xff000000 | c
}

// drawScreen brings the display up to date, a part of it at a time. It says
// whether there is more to do.
func drawScreen() bool {
	p, budget := &pixels, 200
	if p.base == 0 {
		return false
	}
	for row := range screen.Rows {
		for column := range screen.Columns {
			c := screen.Cells[row][column]
			if row == screen.Row && column == screen.Column {
				c |= 0x80
			}
			if p.cells[row][column] == c {
				continue
			}
			if budget--; budget < 0 {
				return true
			}
			p.cells[row][column] = c
			p.draw(row, column, c)
		}
	}
	return false
}

// draw paints one character. The cursor has the colors swapped.
func (p *displayPixels) draw(row, column int, c byte) {
	ink, paper := p.color(true), p.color(false)
	if c&0x80 != 0 {
		ink, paper = paper, ink
	}
	glyph := glyphs[int(c&0x7f-' ')*5:][:5]
	bytes := 4
	if p.half {
		bytes = 2
	}
	at := p.base + uintptr((p.top+row*terminal.CellHeight*p.scale)*p.pitch+(p.left+column*terminal.CellWidth*p.scale)*bytes)
	for y := range terminal.CellHeight {
		var line [terminal.CellWidth]uint32
		for x := range line {
			line[x] = paper
			if x < 5 && y >= 1 && y < 9 && glyph[x]>>(uint(y)-1)&1 != 0 {
				line[x] = ink
			}
		}
		for range p.scale {
			to := at
			for _, color := range line {
				for range p.scale {
					if p.half {
						*(*uint16)(unsafe.Pointer(to)) = uint16(color)
					} else {
						*(*uint32)(unsafe.Pointer(to)) = color
					}
					to += uintptr(bytes)
				}
			}
			at += uintptr(p.pitch)
		}
	}
}
