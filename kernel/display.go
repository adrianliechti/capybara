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
	ink, paper    uint32
	width, height int
	pitch         int // bytes
	scale         int
	left, top     int
	half, swapped bool
	first, last   int                                                  // lines that a card must copy, see gpu.go
	next          uint64                                               // time of the next update
	cells         [terminal.MaxRows][terminal.MaxColumns]terminal.Cell // on the display
}

// start clears the screen. The other fields say how it wants its colors.
func (p *displayPixels) start(base uintptr, width, height, pitch int) {
	p.width, p.height = width, height
	p.pitch = pitch
	p.ink, p.paper = 0xe6ecf0, 0x101923
	p.scale = max(1, width/(terminal.CellWidth*100))
	if hasHostShell() {
		p.ink, p.paper = displayInk, displayPaper
		// Keep at least 80 columns and 24 lines, including the strip and margins.
		p.scale = max(1, min(width/(terminal.CellWidth*86+4), height/(terminal.CellHeight*28+4)))
	}
	columns := (width - 4*p.scale) / (terminal.CellWidth * p.scale)
	rows := (height - 4*p.scale) / (terminal.CellHeight * p.scale)
	if hasHostShell() {
		columns -= 6
		rows -= 4
	}
	screen.Init(columns, rows)
	p.left = (width - screen.Columns*terminal.CellWidth*p.scale) / 2
	p.top = (height - screen.Rows*terminal.CellHeight*p.scale) / 2
	if hasHostShell() {
		p.top += 2 * terminal.CellHeight * p.scale
	}
	p.base = base
	p.clear()
}

func (p *displayPixels) clear() {
	p.fill(0, p.height, p.paper)
	for row := range screen.Rows {
		for col := range screen.Columns {
			p.cells[row][col] = ' '
		}
	}
}

func (p *displayPixels) fill(first, last int, rgb uint32) {
	p.changed(first, last)
	c := p.color(rgb)
	at, end := uintptr(first*p.pitch), uintptr(last*p.pitch)
	for ; at+4 <= end; at += 4 {
		*(*uint32)(unsafe.Pointer(p.base + at)) = c
	}
	if p.half && at+2 <= end {
		*(*uint16)(unsafe.Pointer(p.base + at)) = uint16(c)
	}
}

// showText puts a character on the screen, if there is one.
func showText(ch byte) {
	if pixels.base != 0 && !hdmi.serialOnly {
		screen.Put(ch)
		if hdmi.panel.mode != firstPrompt || screen.Row != 0 {
			hdmi.panel.mode = compact
		}
	}
}

// updateScreen draws what changed, on CPU 0 with the kernel's lock.
func updateScreen(now uint64, deadline *uint64) {
	if hasHostShell() && pixels.base != 0 {
		refreshPanel(now)
	}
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

const (
	displayPaper = 0x23262b
	displayInk   = 0xf5f4ed
	amber        = 0xffcc25
)

var ansi = [...]uint32{0, 0x101214, 0xff726f, 0x91d588, amber, 0x85b9ff, 0xe6a4f3, 0x73d8d2, displayInk}

func (p *displayPixels) color(c uint32) uint32 {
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
	if pixels.base == 0 {
		return false
	}
	more := pixels.drawCells()
	pixels.present()
	return more
}

func (p *displayPixels) drawCells() bool {
	budget := 200
	rows := screen.Rows
	if hasHostShell() {
		p.drawPanel()
		switch hdmi.drawn.mode {
		case startingStorage, startingNetwork:
			return false
		case firstPrompt:
			rows = 1
		}
	}
	for row := range rows {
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
func (p *displayPixels) draw(row, column int, c terminal.Cell) {
	ink, paper := p.ink, p.paper
	if n := c.Foreground(); n != 0 {
		ink = ansi[n]
	}
	if n := c.Background(); n != 0 {
		paper = ansi[n]
	}
	x := p.left + column*terminal.CellWidth*p.scale
	y := p.top + row*terminal.CellHeight*p.scale
	if hdmi.drawn.mode == firstPrompt {
		x = p.width/16 + column*terminal.CellWidth*p.scale
		y = p.height - 4*terminal.CellHeight*p.scale
		ink, paper = displayPaper, amber
	}
	if c&0x80 != 0 {
		ink, paper = paper, ink
	}
	p.glyph(x, y, p.scale, c.Glyph(), ink, paper)
}

func (p *displayPixels) glyph(x, y, scale int, ch byte, ink, paper uint32) {
	if x < 0 || y < 0 || x+terminal.CellWidth*scale > p.width || y+terminal.CellHeight*scale > p.height {
		return
	}
	p.changed(y, y+terminal.CellHeight*scale)
	ink, paper = p.color(ink), p.color(paper)
	if ch < ' ' || ch > '~' {
		ch = '?'
	}
	glyph := glyphs[int(ch-' ')*5:][:5]
	bytes := 4
	if p.half {
		bytes = 2
	}
	at := p.base + uintptr(y*p.pitch+x*bytes)
	for y := range terminal.CellHeight {
		var line [terminal.CellWidth]uint32
		for x := range line {
			line[x] = paper
			if x < 5 && y >= 1 && y < 9 && glyph[x]>>(uint(y)-1)&1 != 0 {
				line[x] = ink
			}
		}
		for range scale {
			to := at
			for _, color := range line {
				for range scale {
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
