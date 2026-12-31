//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/vm"
)

// /dev/dri/card0 is the screen for programs, with the part of Linux's DRM and
// KMS that a display server needs: one screen with one mode. A program draws in
// its own memory (a dumb buffer), makes a picture of it and has that shown. The
// kernel copies the lines that changed to the memory of the display, so the
// drivers behind displayPixels know nothing about programs.
//
// Ctrl-Alt-F1 shows the console, and Ctrl-Alt-F2 the program again.
//
// /dev/dri/renderD128 is the GPU alone, if there is one, see gpu3d.go. The card
// has its calls too.
const (
	cardPath   = "/dev/dri/card0"
	renderPath = "/dev/dri/renderD128"

	cardFiles    = 4 // that are open at the same time
	cardBuffers  = 128
	cardPictures = 16
	cardEvents   = 8
	cardRate     = 60 // pictures a second
	cardSide     = 8192

	cardCRTC      = 1 // the numbers of the only ones
	cardConnector = 2
	cardEncoder   = 3
	cardFirst     = 16  // number of the first picture
	cardScreen    = 127 // of a path, before somebody opens it
	cardRender    = 128

	eventBytes = 32
)

// A picture is a part of a buffer, and keeps its memory.
type cardPicture struct {
	memory                       *sharedMemory // nil if this is free
	offset, pitch, width, height uint32
}

type cardFlip struct {
	tag, time uint64
	sequence  uint32
}

type cardClient struct {
	app        *application // nil if this is free
	render     bool         // only the GPU
	context    bool         // the driver of the GPU knows it
	buffers    [cardBuffers]cardMemory
	pictures   [cardPictures]cardPicture
	events     [cardEvents]cardFlip // that the program has not read
	head, tail uint32
	flip       cardFlip // that the display has not finished
	flipping   bool
	tell       bool // the program wants to know when it has
}

type cardMemory struct {
	memory *sharedMemory
	size   uint64
	job    uint64 // of the GPU, the last with this buffer
}

// cardWords are what a program passes for a call. A driver gets a copy, since
// the compiler could not keep them on the stack otherwise.
type cardWords = [32]uint32

var cards struct {
	files  [cardFiles]cardClient
	master *cardClient // who decides what the screen shows
	shown  cardPicture
	id     uint32     // its number
	x, y   uint32     // of the screen in the picture
	hidden bool       // the console has the screen for a while
	gpu    programGPU // or nil
}

// programScreen says whether a program has the screen and the keyboard.
func programScreen() bool { return cards.shown.memory != nil && !cards.hidden }

// reclaimScreen is for the last words of the kernel.
func reclaimScreen() {
	if programScreen() {
		cards.shown.memory, pixels.busy = nil, false
		pixels.repaint()
	}
}

func (p *process) canDisplay() bool {
	return p.config.Display && p.native() && !p.tool && !p.admin
}

// findDisplay looks for the devices of this file and of input.go.
func (p *process) findDisplay(path []byte, f *description) bool {
	if !p.canDisplay() {
		return false
	}
	switch string(path) {
	case cardPath:
		f.kind, f.id = cardFile, cardScreen
		return pixels.base != 0
	case renderPath:
		f.kind, f.id = cardFile, cardRender
		return cards.gpu != nil
	}
	return findEvents(path, f)
}

// openCard makes the first program the master, unless it only wants the GPU.
func (p *process) openCard(render bool, flags uint64) uint64 {
	for i := range cards.files {
		c := &cards.files[i]
		if c.app != nil {
			continue
		}
		fd := p.newFile(cardFile, flags, i)
		if int64(fd) >= 0 {
			*c = cardClient{app: p.app, render: render}
			if cards.master == nil && !render {
				cards.master = c
			}
		}
		return fd
	}
	return tooManyFiles
}

// onlyGPU tells the two devices apart.
func (f *description) onlyGPU() bool {
	return f.id == cardRender || f.id < cardFiles && cards.files[f.id].render
}

func (c *cardClient) close() {
	c.abdicate()
	for i := range c.pictures {
		c.pictures[i].drop()
	}
	for i := range c.buffers {
		if m := c.buffers[i].memory; m != nil {
			m.release()
		}
	}
	if cards.gpu != nil {
		cards.gpu.leave(c)
	}
	*c = cardClient{}
}

// number is that of the program for a GPU, from 1.
func (c *cardClient) number() uint32 {
	return uint32((uintptr(unsafe.Pointer(c))-uintptr(unsafe.Pointer(&cards.files)))/unsafe.Sizeof(*c)) + 1
}

func (v *cardPicture) drop() {
	if v.memory != nil {
		v.memory.release()
	}
	*v = cardPicture{}
}

// abdicate gives the screen back to the console.
func (c *cardClient) abdicate() {
	if cards.master == c {
		cards.master = nil
		showPicture(cardPicture{}, 0)
	}
}

// showPicture chooses what the screen has from now on, without drawing it.
func showPicture(v cardPicture, id uint32) {
	before, had := cards.shown, programScreen()
	if v.memory != nil {
		v.memory.users++
	}
	cards.shown, cards.id = v, id
	before.drop()
	if v.memory == nil {
		cards.hidden = false
	}
	if has := programScreen(); has != had {
		switchScreen(has)
	}
}

// hideProgram shows the console or the program, whose turn it is to draw.
func hideProgram(hide bool) {
	if cards.shown.memory == nil || cards.hidden == hide {
		return
	}
	cards.hidden = hide
	switchScreen(!hide)
}

func switchScreen(program bool) {
	releaseInputs()
	if pixels.hold(); !programScreen() {
		pixels.repaint()
	}
	pixels.busy = false
	if program {
		drawPicture(0, pixels.height)
	}
}

// drawPicture copies lines to the screen. Others have the kernel meanwhile.
func drawPicture(first, last int) {
	p := &pixels
	first, last = max(first, 0), min(last, p.height)
	if first >= last || !programScreen() {
		return
	}
	p.hold()
	if programScreen() { // still, after the wait
		v := cards.shown
		v.offset += cards.y*v.pitch + 4*cards.x
		v.memory.users++
		x, y := cards.x, cards.y
		if v.memory.object != 0 {
			pitch := uint64(v.pitch)
			cards.gpu.settle(v.memory, uint64(v.offset)+uint64(first)*pitch, uint64(v.offset)+uint64(last)*pitch)
		}
		unlock()
		if v.memory.object == 0 || !cards.gpu.scan(v.memory.object, x, y) {
			p.changed(first, last)
			for y := first; y < last; y++ {
				p.copyLine(&v, y)
			}
			p.present()
		}
		lock()
		v.memory.release()
	}
	p.busy = false
}

func (p *displayPixels) copyLine(v *cardPicture, y int) {
	from := uint64(v.offset) + uint64(y)*uint64(v.pitch)
	to := p.base + uintptr(y*p.pitch)
	for left := uint64(p.width) * 4; left != 0; {
		n := min(left, pageSize-from&pageMask)
		page := v.memory.peek(from)
		var data []byte
		if page != 0 {
			data = physicalMemory(uint64(page)+from&pageMask, n)
		}
		switch {
		case page == 0: // nobody has drawn there
			size := n
			if p.half {
				size /= 2
			}
			clear(raw(uint64(to), size))
			to += uintptr(size)
		case p.half:
			for i := uint64(0); i < n; i += 4 {
				*(*uint16)(unsafe.Pointer(to)) = uint16(p.color(*(*uint32)(unsafe.Pointer(&data[i]))))
				to += 2
			}
		case p.swapped:
			for i := uint64(0); i < n; i += 4 {
				*(*uint32)(unsafe.Pointer(to)) = p.color(*(*uint32)(unsafe.Pointer(&data[i])))
				to += 4
			}
		default:
			buffer.Copy(raw(uint64(to), n), data)
			to += uintptr(n)
		}
		from, left = from+n, left-n
	}
}

// pollCard finishes flips at the rate of a display, on CPU 0.
func pollCard(now uint64, deadline *uint64) {
	for i := range cards.files {
		c := &cards.files[i]
		if !c.flipping {
			continue
		}
		if now < c.flip.time {
			*deadline = min(*deadline, c.flip.time)
			continue
		}
		c.flipping = false
		if c.tell {
			c.events[c.tail%cardEvents] = c.flip
			c.tail++
			c.app.wake()
		}
	}
}

func (p *process) readCard(f *description, addr, size uint64) uint64 {
	c := &cards.files[f.id]
	n := min(size/eventBytes, uint64(c.tail-c.head))
	if c.tail == c.head {
		return again
	}
	if n == 0 {
		return 0
	}
	dst := p.user(addr, n*eventBytes, vm.Write)
	if dst == nil {
		return badAddress
	}
	for i := range n {
		e := &c.events[c.head%cardEvents]
		c.head++
		at := system.nanoseconds(e.time)
		w := (*[eventBytes / 4]uint32)(unsafe.Pointer(&dst[i*eventBytes]))
		*w = [...]uint32{2, eventBytes, uint32(e.tag), uint32(e.tag >> 32), // DRM_EVENT_FLIP_COMPLETE
			uint32(at / 1e9), uint32(at % 1e9 / 1000), e.sequence, cardCRTC}
	}
	p.settle(f)
	return n * eventBytes
}

func (c *cardClient) buffer(handle uint32) *cardMemory {
	if handle == 0 || handle > cardBuffers || c.buffers[handle-1].memory == nil {
		return nil
	}
	return &c.buffers[handle-1]
}

// unused returns a place for a new buffer, or nil.
func (c *cardClient) unused() *cardMemory {
	for i := range c.buffers {
		if b := &c.buffers[i]; b.memory == nil {
			return b
		}
	}
	return nil
}

func (c *cardClient) handle(b *cardMemory) uint32 {
	return uint32((uintptr(unsafe.Pointer(b))-uintptr(unsafe.Pointer(&c.buffers)))/unsafe.Sizeof(*b)) + 1
}

func (c *cardClient) picture(id uint32) *cardPicture {
	id -= cardFirst
	if id >= cardPictures || c.pictures[id].memory == nil {
		return nil
	}
	return &c.pictures[id]
}

// mapCard has the number of a buffer in the upper half of the offset.
func (p *process) mapCard(f *description, addr, size, prot, flags, offset uint64) uint64 {
	if f.flags&pathOnly != 0 {
		return badFD
	}
	b := cards.files[f.id].buffer(uint32(offset >> 32))
	offset = uint64(uint32(offset))
	if b == nil || flags&3 == 2 || offset > b.size || size > b.size-offset {
		return invalid
	}
	at := p.mapBacked(addr, size, prot, flags, fileMapping{base: offset, shared: b.memory})
	if int64(at) >= 0 {
		b.memory.users++
	}
	return at
}

// cardIOCTL works with a copy of the program's words, which others could
// change meanwhile.
func (p *process) cardIOCTL(f *description, request, arg uint64) uint64 {
	const kernelWrites = 2 << 30
	size := request >> 16 & 0x3fff
	var w [32]uint32
	if request>>8&0xff != 'd' {
		return notTTY
	}
	if size > uint64(unsafe.Sizeof(w)) || size&3 != 0 {
		return invalid
	}
	local := unsafe.Slice((*byte)(unsafe.Pointer(&w)), size)
	if size != 0 {
		in := p.user(arg, size, vm.Read)
		if in == nil {
			return badAddress
		}
		copy(local, in)
	}
	f.refs++ // another thread can close it during a copy to the screen
	result := p.cardCall(&cards.files[f.id], request, &w)
	p.dropFile(f)
	if request&kernelWrites != 0 && result == 0 {
		p.activate()
		out := p.user(arg, size, vm.Write)
		if out == nil {
			return badAddress
		}
		copy(out, local)
	}
	return result
}

func pair(w *[32]uint32, i int) uint64 { return uint64(w[i]) | uint64(w[i+1])<<32 }

func (p *process) cardCall(c *cardClient, request uint64, w *[32]uint32) uint64 {
	const (
		notSupported = ^uint64(94) // EOPNOTSUPP
		noDevice     = ^uint64(5)  // ENXIO
		denied       = ^uint64(12) // EACCES
	)
	const ownFirst, ownLast, closeBuffer = 0x40, 0x9f, 0x40086409
	if n := request & 0xff; n >= ownFirst && n <= ownLast {
		if cards.gpu == nil {
			return invalid
		}
		words, result := cards.gpu.call(p, c, n-ownFirst, *w)
		*w = words
		return result
	}
	const version, capability = 0xc0406400, 0xc010640c
	if c.render && request != version && request != capability && request != closeBuffer {
		return denied
	}
	width, height := uint32(pixels.width), uint32(pixels.height)
	switch request {
	case version:
		w[0], w[1], w[2] = 1, 0, 0
		ok := true
		name := "capybara"
		if cards.gpu != nil {
			name = cards.gpu.name()
		}
		for i, text := range [...]string{name, "20260101", "Capybara OS"} {
			ok = p.cardText(pair(w, 6+4*i), &w[4+4*i], text) && ok
			w[5+4*i] = 0
		}
		if !ok {
			return badAddress
		}
		return 0
	case capability:
		value := uint32(0)
		switch w[0] {
		case 1, 6: // DUMB_BUFFER, TIMESTAMP_MONOTONIC
			value = 1
		case 3: // DUMB_PREFERRED_DEPTH
			value = 24
		case 0x12: // CRTC_IN_VBLANK_EVENT
			value = 1
		case 2, 4, 5, 7, 0x10, 0x11, 0x13, 0x14, 0x15:
		case 8, 9: // CURSOR_WIDTH and HEIGHT
			value = 64
		default:
			return invalid
		}
		w[2], w[3] = value, 0
		return 0
	case 0x4010640d: // SET_CLIENT_CAP
		return notSupported // no planes and no atomic changes
	case 0x641e: // SET_MASTER
		if cards.master != nil && cards.master != c {
			return busy
		}
		cards.master = c
		return 0
	case 0x641f: // DROP_MASTER
		if cards.master != c {
			return invalid
		}
		c.abdicate()
		return 0
	case 0xc04064a0: // GETRESOURCES
		var ids [cardPictures]uint32
		n := 0
		for i := range c.pictures {
			if c.pictures[i].memory != nil {
				ids[n] = cardFirst + uint32(i)
				n++
			}
		}
		if !p.cardList(pair(w, 0), &w[8], ids[:n]) || !p.cardList(pair(w, 2), &w[9], []uint32{cardCRTC}) ||
			!p.cardList(pair(w, 4), &w[10], []uint32{cardConnector}) || !p.cardList(pair(w, 6), &w[11], []uint32{cardEncoder}) {
			return badAddress
		}
		w[12], w[13], w[14], w[15] = 1, cardSide, 1, cardSide
		return 0
	case 0xc05064a7: // GETCONNECTOR
		if w[12] != cardConnector {
			return noEntry
		}
		var mode [17]uint32
		cardMode(&mode)
		if w[8] != 0 {
			if out := p.user(pair(w, 2), 68, vm.Write); out == nil {
				return badAddress
			} else {
				copy(out, unsafe.Slice((*byte)(unsafe.Pointer(&mode)), 68))
			}
		}
		w[8], w[9] = 1, 0
		if !p.cardList(pair(w, 0), &w[10], []uint32{cardEncoder}) {
			return badAddress
		}
		w[11] = cardEncoder
		w[13], w[14], w[15] = 11, 1, 1 // HDMI-A-1, connected
		// Nobody has told how large it is: 96 dots per inch.
		w[16], w[17], w[18], w[19] = width*254/960, height*254/960, 1, 0
		return 0
	case 0xc01464a6: // GETENCODER
		if w[0] != cardEncoder {
			return noEntry
		}
		w[1], w[2], w[3], w[4] = 2, cardCRTC, 1, 0 // TMDS
		return 0
	case 0xc06864a1: // GETCRTC
		if w[3] != cardCRTC {
			return noEntry
		}
		w[4], w[5], w[6], w[7], w[8] = cards.id, cards.x, cards.y, 0, 0
		if cards.shown.memory != nil {
			w[8] = 1
			cardMode((*[17]uint32)(w[9:26]))
		}
		return 0
	case 0xc06864a2: // SETCRTC
		return p.setCRTC(c, w)
	case 0xc01864b0: // PAGE_FLIP
		const event = 1
		v := c.picture(w[1])
		switch {
		case cards.master != c:
			return denied
		case w[0] != cardCRTC || v == nil:
			return noEntry
		case w[2]&^event != 0 || w[3] != 0:
			return invalid
		case v.width < cards.x+width || v.height < cards.y+height:
			return ^uint64(27) // ENOSPC
		case cards.shown.memory == nil || c.flipping || c.tail-c.head == cardEvents:
			return busy
		}
		// Drivers do not say when a display begins with a new picture. Pretend
		// that they all do so at the same regular times.
		frame := counter()/(frequency()/cardRate) + 1
		c.flip = cardFlip{tag: pair(w, 4), time: frame * (frequency() / cardRate), sequence: uint32(frame)}
		c.flipping, c.tell = true, w[2]&event != 0
		showPicture(*v, w[1])
		drawPicture(0, pixels.height)
		if thisCPU().index == 0 {
			thisCPU().yield = true
		} else {
			sendKick(0)
		}
		return 0
	case 0xc01864b1: // DIRTYFB
		return p.dirtyPicture(c, w)
	case 0xc02064b2: // CREATE_DUMB
		if w[0] == 0 || w[1] == 0 || w[0] > cardSide || w[1] > cardSide || w[2] != 32 || w[3] != 0 {
			return invalid
		}
		b := c.unused()
		if b == nil {
			return noMemory
		}
		pitch := (w[1]*4 + 63) &^ 63
		size := vm.Length(uint64(pitch) * uint64(w[0]))
		m := p.newShared(size)
		if m == nil {
			return noMemory
		}
		*b = cardMemory{memory: m, size: size}
		w[4], w[5], w[6], w[7] = c.handle(b), pitch, uint32(size), uint32(size>>32)
		return 0
	case 0xc01064b3: // MAP_DUMB
		if c.buffer(w[0]) == nil {
			return noEntry
		}
		w[2], w[3] = 0, w[0] // see mapCard
		return 0
	case 0xc00464b4, closeBuffer: // and DESTROY_DUMB
		b := c.buffer(w[0])
		if b == nil {
			return invalid
		}
		b.memory.release()
		*b = cardMemory{}
		return 0
	case 0xc01c64ae: // ADDFB
		if w[4] != 32 || w[5] != 24 && w[5] != 32 {
			return invalid
		}
		return c.addPicture(w, w[6], w[3], 0)
	case 0xc06864b8: // ADDFB2
		const xrgb, argb, modifiers = 0x34325258, 0x34325241, 2
		if w[3] != xrgb && w[3] != argb || w[4]&^modifiers != 0 || w[4] != 0 && pair(w, 18) != 0 {
			return invalid
		}
		return c.addPicture(w, w[5], w[9], w[13])
	case 0xc00464af: // RMFB
		v := c.picture(w[0])
		if v == nil {
			return noEntry
		}
		if cards.master == c && cards.id == w[0] {
			showPicture(cardPicture{}, 0)
		}
		v.drop()
		return 0
	case 0xc01c64a3, 0xc02464bb: // CURSOR, CURSOR2
		return noDevice
	}
	return invalid
}

func (c *cardClient) addPicture(w *[32]uint32, handle, pitch, offset uint32) uint64 {
	width, height := w[1], w[2]
	b := c.buffer(handle)
	if b == nil {
		return noEntry
	}
	if width == 0 || height == 0 || width > cardSide || height > cardSide || pitch < 4*width || (pitch|offset)&3 != 0 ||
		uint64(offset)+uint64(pitch)*uint64(height-1)+4*uint64(width) > b.size {
		return invalid
	}
	for i := range c.pictures {
		if v := &c.pictures[i]; v.memory == nil {
			b.memory.users++
			*v = cardPicture{b.memory, offset, pitch, width, height}
			w[0] = cardFirst + uint32(i)
			return 0
		}
	}
	return noMemory
}

func (p *process) setCRTC(c *cardClient, w *[32]uint32) uint64 {
	const denied, keep = ^uint64(12), ^uint32(0)
	id, valid := w[4], w[8] != 0
	switch {
	case cards.master != c:
		return denied
	case w[3] != cardCRTC:
		return noEntry
	case !valid:
		showPicture(cardPicture{}, 0)
		return 0
	}
	if id == keep {
		id = cards.id
	}
	v := c.picture(id)
	if v == nil {
		return noEntry
	}
	var mode [17]uint32
	cardMode(&mode)
	if w[2] != 1 || w[10]&0xffff != mode[1]&0xffff || w[12]>>16 != mode[3]>>16 {
		return invalid
	}
	list := p.user(pair(w, 0), 4, vm.Read)
	if list == nil {
		return badAddress
	}
	if *(*uint32)(unsafe.Pointer(&list[0])) != cardConnector {
		return noEntry
	}
	x, y := w[5], w[6]
	if x > cardSide || y > cardSide || v.width < x+uint32(pixels.width) || v.height < y+uint32(pixels.height) {
		return ^uint64(27) // ENOSPC
	}
	cards.x, cards.y = x, y
	had := programScreen()
	showPicture(*v, id)
	if had {
		drawPicture(0, pixels.height)
	}
	return 0
}

// dirtyPicture draws the lines of the shown picture that a program names.
func (p *process) dirtyPicture(c *cardClient, w *[32]uint32) uint64 {
	const copies, maxClips = 1, 256
	if c.picture(w[0]) == nil {
		return noEntry
	}
	n := w[3]
	if n > maxClips || w[1]&^3 != 0 || (n == 0) != (pair(w, 4) == 0) {
		return invalid
	}
	if cards.master != c || cards.id != w[0] {
		return 0
	}
	if n == 0 {
		drawPicture(0, pixels.height)
		return 0
	}
	// Adjacent ones are drawn together, others one by one.
	var clips [maxClips][2]uint16
	in := p.user(pair(w, 4), uint64(n)*8, vm.Read)
	if in == nil {
		return badAddress
	}
	for i := range n {
		v := (*[4]uint16)(unsafe.Pointer(&in[8*i]))
		clips[i] = [2]uint16{v[1], v[3]}
	}
	step := 1
	if w[1]&copies != 0 {
		step = 2 // pairs of source and destination
	}
	first, last := 0, 0
	for i := step - 1; i < int(n); i += step {
		from, to := int(clips[i][0]), int(clips[i][1])
		if first != last && from <= last && to >= first {
			first, last = min(first, from), max(last, to)
			continue
		}
		drawPicture(first-int(cards.y), last-int(cards.y))
		first, last = from, to
	}
	drawPicture(first-int(cards.y), last-int(cards.y))
	return 0
}

// cardMode describes the only mode, with the usual gaps of a flat display.
func cardMode(w *[17]uint32) {
	width, height := uint32(pixels.width), uint32(pixels.height)
	lines := height + 31
	*w = [17]uint32{
		0: (width + 160) * lines * cardRate / 1000, // kHz
		1: width | (width+48)<<16, 2: width + 80 | (width+160)<<16,
		3: height << 16, 4: height + 3 | (height+8)<<16, 5: lines,
		6: cardRate, 7: 1 | 8, 8: 1<<3 | 1<<6, // preferred, of the driver
	}
	name := unsafe.Slice((*byte)(unsafe.Pointer(&w[9])), 32)
	n := decimal(name, uint64(width))
	name[n] = 'x'
	decimal(name[n+1:], uint64(height))
}

// cardList fills an array of the program if it has room, and says how long it
// is.
func (p *process) cardList(addr uint64, count *uint32, values []uint32) bool {
	n := uint32(len(values))
	if n != 0 && *count >= n {
		out := p.user(addr, uint64(n)*4, vm.Write)
		if out == nil {
			return false
		}
		copy(unsafe.Slice((*uint32)(unsafe.Pointer(&out[0])), n), values)
	}
	*count = n
	return true
}

func (p *process) cardText(addr uint64, size *uint32, text string) bool {
	if n := min(*size, uint32(len(text))); n != 0 && addr != 0 {
		out := p.user(addr, uint64(n), vm.Write)
		if out == nil {
			return false
		}
		copy(out, text)
	}
	*size = uint32(len(text))
	return true
}
