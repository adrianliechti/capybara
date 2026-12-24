//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/display"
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
	base uintptr // zero without a screen
	display.Surface
	flush            func() bool // nil for a framebuffer that the hardware scans directly
	drawing, restore bool
	scale            int
	left, top        int
	next             uint64                                      // time of the next update
	cells            [terminal.MaxRows][terminal.MaxColumns]byte // on the display
}

// start clears the screen. The other fields say how it wants its colors.
func (p *displayPixels) start(base uintptr, width, height, pitch int) {
	p.Width, p.Height, p.Pitch = width, height, pitch
	p.Data = bytesOf(base, uintptr(height*pitch))
	p.scale = max(1, width/(terminal.CellWidth*100))
	columns := (width - 4*p.scale) / (terminal.CellWidth * p.scale)
	rows := (height - 4*p.scale) / (terminal.CellHeight * p.scale)
	screen.Init(columns, rows)
	p.left = (width - screen.Columns*terminal.CellWidth*p.scale) / 2
	p.top = (height - screen.Rows*terminal.CellHeight*p.scale) / 2
	p.base = base
	p.clear()
}

func (p *displayPixels) clear() {
	background := p.color(false)
	if p.Half {
		background |= background << 16
	}
	end := uintptr(len(p.Data))
	for at := uintptr(0); at+4 <= end; at += 4 {
		*(*uint32)(unsafe.Pointer(p.base + at)) = background
	}
	if end%4 == 2 {
		*(*uint16)(unsafe.Pointer(p.base + end - 2)) = uint16(background)
	}
	clear(p.cells[:])
}

// Both the text console and applications use this operation. VirtIO
// needs an explicit transfer, while a firmware framebuffer is live.
func (p *displayPixels) present() bool {
	barrier()
	return p.flush == nil || p.flush()
}

// showText puts a character on the screen, if there is one.
func showText(ch byte) {
	if pixels.base != 0 {
		screen.Put(ch)
	}
}

// updateScreen draws what changed, on CPU 0 with the kernel's lock.
func updateScreen(now uint64, deadline *uint64) {
	if !screen.Changed || pixels.base == 0 || window.owner != nil || pixels.drawing {
		return
	}
	if now >= pixels.next {
		// The other CPUs go on meanwhile. What they print after this
		// counts as a new change.
		screen.Changed, pixels.drawing = false, true
		restore := pixels.restore
		pixels.restore = false
		unlock()
		if restore {
			pixels.clear()
		}
		more := drawScreen()
		if !more {
			pixels.present()
		}
		lock()
		pixels.drawing = false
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
	return p.Color(c)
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
	if p.Half {
		bytes = 2
	}
	at := p.base + uintptr((p.top+row*terminal.CellHeight*p.scale)*p.Pitch+(p.left+column*terminal.CellWidth*p.scale)*bytes)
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
					if p.Half {
						*(*uint16)(unsafe.Pointer(to)) = uint16(color)
					} else {
						*(*uint32)(unsafe.Pointer(to)) = color
					}
					to += uintptr(bytes)
				}
			}
			at += uintptr(p.Pitch)
		}
	}
}
