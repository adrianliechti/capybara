//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/terminal"
)

// The console on a screen, in a mode that the firmware chose. Reading its
// memory back is slow, so text lives in a grid of characters, and only those
// that changed are drawn, a few times each second.
var (
	screen terminal.Screen
	pixels displayPixels
)

type displayPixels struct {
	base          uintptr // zero without a screen
	pitch         int     // bytes
	scale         int
	left, top     int
	half, swapped bool
	next          uint64                                      // time of the next update
	cells         [terminal.MaxRows][terminal.MaxColumns]byte // on the display
}

// start clears the screen. The other fields say how it wants its colors.
func (p *displayPixels) start(base uintptr, width, height, pitch int) {
	p.pitch = pitch
	p.scale = max(1, width/(terminal.CellWidth*100))
	columns := (width - 4*p.scale) / (terminal.CellWidth * p.scale)
	rows := (height - 4*p.scale) / (terminal.CellHeight * p.scale)
	screen.Init(columns, rows)
	p.left = (width - screen.Columns*terminal.CellWidth*p.scale) / 2
	p.top = (height - screen.Rows*terminal.CellHeight*p.scale) / 2
	p.base = base
	background := p.color(false)
	for at := uintptr(0); at < uintptr(pitch)*uintptr(height); at += 4 {
		*(*uint32)(unsafe.Pointer(p.base + at)) = background
	}
}

// showText puts a character on the screen, if there is one.
func showText(ch byte) {
	if pixels.base != 0 {
		screen.Put(ch)
	}
}

// updateScreen draws what changed, on CPU 0 with the kernel's lock.
func updateScreen(now uint64, deadline *uint64) {
	if !screen.Changed || pixels.base == 0 {
		return
	}
	if now >= pixels.next {
		// The other CPUs go on meanwhile. What they print after this
		// counts as a new change.
		screen.Changed = false
		unlock()
		more := drawScreen()
		lock()
		if more {
			screen.Changed = true
		} else {
			pixels.next = now + frequency()/30
		}
	}
	*deadline = min(*deadline, max(pixels.next, now+frequency()/1000))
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
