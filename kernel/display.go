//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/terminal"
)

// The screen. A driver gives it memory to draw in with start: the firmware's
// picture on a PC or a Raspberry Pi, or the memory that a graphics card copies.
// Either the console draws there or a program does, see card.go.
//
// Reading that memory back is slow, so the console's text lives in a grid of
// characters, and only those that changed are drawn, a few times each second.
var (
	screen terminal.Screen
	pixels displayPixels
)

// A change to the glyph set needs a matching run of tools/font/build.sh.
var _ [2 * terminal.AtlasSize]byte = [len(fontOffsets)]byte{}

// A displayCard does not read the memory by itself. It has to be told which
// lines have changed, and does not wait until they are on the display.
type displayCard interface {
	show(p *displayPixels, first, last int)
}

type displayPixels struct {
	card          displayCard // or nil
	busy          bool        // somebody draws, without the kernel's lock
	base          uintptr     // zero without a screen
	ink, paper    uint32
	width, height int
	pitch         int // bytes
	scale         int
	left, top     int
	half, swapped bool
	panel         bool                                                 // show the host shell header
	medium        bool                                                 // the large font at 9 by 15 dots, for a small panel
	first, last   int                                                  // lines that the card must show
	next          uint64                                               // time of the next update
	cells         [terminal.MaxRows][terminal.MaxColumns]terminal.Cell // on the display
}

// start clears the screen. The other fields say how it wants its colors.
func (p *displayPixels) start(base uintptr, width, height, pitch int) {
	p.base, p.width, p.height, p.pitch = base, width, height, pitch
	p.layout(false)
}

// layout gives a console guest the whole display. Restore the shell's font,
// margins and header when it gives the keyboard back.
func (p *displayPixels) layout(full bool) {
	width, height := p.width, p.height
	p.panel = hasHostShell() && !full
	hdmi.painted = false
	hdmi.drawn = hostPanel{}
	p.ink, p.paper = 0xe6ecf0, 0x101923
	p.scale = max(1, width/(terminal.CellWidth*100))
	if p.panel {
		p.ink, p.paper = displayInk, displayPaper
		// Keep at least 80 columns and 24 lines, including the strip and margins.
		p.scale = max(1, min(width/(terminal.CellWidth*86+4), height/(terminal.CellHeight*28+4)))
	}
	// A small panel such as 640 by 480 can take the more readable 9 by 15 font.
	p.medium = full && p.scale == 1 && height >= 24*(fontHeight/2)+4
	w, h := p.cell()
	columns, rows := (width-4*p.scale)/w, (height-4*p.scale)/h
	if p.panel {
		columns -= 6
		rows -= 4
	}
	screen.Init(columns, rows)
	p.left, p.top = (width-screen.Columns*w)/2, (height-screen.Rows*h)/2
	if p.panel {
		p.top += 2 * h
	}
	if !programScreen() {
		p.clear()
	}
}

// repaint gives the console its screen back.
func (p *displayPixels) repaint() {
	hdmi.painted, hdmi.drawn = false, hostPanel{}
	p.clear()
	screen.Changed = true
}

// hold waits until nobody else draws. The caller resets busy.
func (p *displayPixels) hold() {
	for p.busy {
		breathe()
	}
	p.busy = true
}

// present has the card show the lines that were drawn.
func (p *displayPixels) present() {
	first, last := p.first, p.last
	p.first, p.last = p.height, 0
	if p.card != nil && first < last {
		p.card.show(p, first, last)
	}
}

// changed notes which lines present has to show.
func (p *displayPixels) changed(first, last int) {
	p.first, p.last = min(p.first, first), max(p.last, last)
}

// cell is the size of a character in dots.
func (p *displayPixels) cell() (width, height int) {
	if p.medium {
		return fontWidth / 2, fontHeight / 2
	}
	return terminal.CellWidth * p.scale, terminal.CellHeight * p.scale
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
	first, last = max(first, 0), min(last, p.height)
	if first >= last {
		return
	}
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
	if programScreen() || pixels.busy {
		return
	}
	if pixels.panel && pixels.base != 0 {
		refreshPanel(now)
	}
	if !screen.Changed || pixels.base == 0 {
		return
	}
	if now >= pixels.next {
		// The other CPUs go on meanwhile. What they print after this
		// counts as a new change.
		screen.Changed, pixels.busy = false, true
		unlock()
		more := drawScreen()
		lock()
		pixels.busy = false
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

var ansi = [...]uint32{0x101214, 0xff726f, 0x91d588, amber, 0x85b9ff, 0xe6a4f3, 0x73d8d2, displayInk,
	0x7d838c, 0xff9c99, 0xb4e8ac, 0xffdd70, 0xaed0ff, 0xf1c6f9, 0xa3ece7, 0xffffff}

// paletteColor is for the numbers of a terminal.Cell, except for zero.
func paletteColor(n int) uint32 {
	if n <= len(ansi) {
		return ansi[n-1]
	}
	return terminal.RGB(n - 1)
}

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
	if pixels.base == 0 || programScreen() {
		return false
	}
	more := pixels.drawCells()
	pixels.present()
	return more
}

func (p *displayPixels) drawCells() bool {
	budget := 200
	rows := screen.Rows
	if p.panel {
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
			if row == screen.Row && column == screen.Column && !screen.Hidden {
				c |= terminal.Cursor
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
		ink = paletteColor(n)
	}
	if n := c.Background(); n != 0 {
		paper = paletteColor(n)
	}
	if c.Reversed() {
		ink, paper = paper, ink
	}
	width, height := p.cell()
	x := p.left + column*width
	y := p.top + row*height
	if hdmi.drawn.mode == firstPrompt {
		x = p.width/16 + column*terminal.CellWidth*p.scale
		y = p.height - 4*terminal.CellHeight*p.scale
		ink, paper = displayPaper, amber
	}
	if c&terminal.Cursor != 0 {
		ink, paper = paper, ink
	}
	if p.medium {
		if x < 0 || y < 0 || x+width > p.width || y+height > p.height {
			return
		}
		n, ok := terminal.Atlas(c.Glyph())
		p.changed(y, y+height)
		p.smooth(x, y, width, height, n, ink, paper) // a space if it is not there
		if ok {
			return
		}
		x, y = x+(width-terminal.CellWidth)/2, y+(height-terminal.CellHeight)/2
	}
	p.glyph(x, y, p.scale, c.Glyph(), ink, paper)
}

func (p *displayPixels) glyph(x, y, scale, ch int, ink, paper uint32) {
	if x < 0 || y < 0 || x+terminal.CellWidth*scale > p.width || y+terminal.CellHeight*scale > p.height {
		return
	}
	p.changed(y, y+terminal.CellHeight*scale)
	if scale > 1 {
		if n, ok := terminal.Atlas(ch); ok {
			p.smooth(x, y, terminal.CellWidth*scale, terminal.CellHeight*scale, n, ink, paper)
			return
		}
	}
	base, extra := terminal.Draw(ch)
	if base < ' ' || base > '~' {
		base = '?'
	}
	ink, paper = p.color(ink), p.color(paper)
	glyph := glyphs[int(base-' ')*5:][:5]
	bytes := 4
	if p.half {
		bytes = 2
	}
	at := p.base + uintptr(y*p.pitch+x*bytes)
	for y := range terminal.CellHeight {
		var line [terminal.CellWidth]uint32
		for x := range line {
			line[x] = paper
			if x < 5 && y >= 1 && y < 9 && glyph[x]>>(uint(y)-1)&1 != 0 || extra[y]>>x&1 != 0 {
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

// smooth draws a character of the large font. Its cells fit three dots of the
// small one exactly. Other sizes take the mean of four places for each dot.
func (p *displayPixels) smooth(x, y, width, height, n int, ink, paper uint32) {
	var levels [fontWidth * fontHeight]byte
	at := int(fontOffsets[2*n]) | int(fontOffsets[2*n+1])<<8
	for i := 0; i < len(levels); at++ {
		run := fontRuns[at]
		for range int(run&15) + 1 {
			levels[i] = run >> 4
			i++
		}
	}
	// Four times the 15 levels, as every dot is a sum of four.
	var shades [61]uint32
	for i := range uint32(len(shades)) {
		mix := func(shift int) uint32 {
			return ((ink>>shift&255)*i + (paper>>shift&255)*(60-i)) / 60 << shift
		}
		shades[i] = p.color(mix(16) | mix(8) | mix(0))
	}
	bytes := 4
	if p.half {
		bytes = 2
	}
	for row := range height {
		to := p.base + uintptr((y+row)*p.pitch+x*bytes)
		upper := levels[(4*row+1)*fontHeight/(4*height)*fontWidth:][:fontWidth]
		lower := levels[(4*row+3)*fontHeight/(4*height)*fontWidth:][:fontWidth]
		for column := range width {
			a, b := (4*column+1)*fontWidth/(4*width), (4*column+3)*fontWidth/(4*width)
			color := shades[upper[a]+upper[b]+lower[a]+lower[b]]
			if p.half {
				*(*uint16)(unsafe.Pointer(to)) = uint16(color)
			} else {
				*(*uint32)(unsafe.Pointer(to)) = color
			}
			to += uintptr(bytes)
		}
	}
}
