//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// The VideoCore VII of a Pi 5, Broadcom's V3D 7.1, behind the calls of the v3d
// driver. It draws, and the firmware's picture stays what the monitor shows.
//
// Nobody has a manual for it. Linux has a driver, under a licence that does not
// fit here. So one reader wrote down what the hardware does, in words and
// tables, and this driver is written from that text alone, without a look at
// Linux. The calls are from the header that Mesa has under the MIT licence.
//
// It has not run on a board yet.
const (
	v3dHub   = directMap + 0x1002000000
	v3dCore  = directMap + 0x1002008000
	v3dState = directMap + 0x1002030800 // powers and resets the rest
	v3dReset = directMap + 0x107d200304 // in the power manager of the SoC

	v3dClock = 5 // of the firmware

	v3dPending = 0x50 // of the hub and the core
	v3dClear   = 0x58
	v3dUnmask  = 0x64

	v3dRendered = 1 << 0 // pending in the core
	v3dBinned   = 1 << 1
	v3dStarved  = 1 << 2
	v3dFaults   = 1<<3 | 1<<4 | 1<<5 // in the hub

	v3dValid = 3 << 28 // and writable, a page

	v3dSpace   = 1 << 20        // pages of 4 GiB
	v3dTable   = 2              // blocks of a table for them
	v3dExtra   = blockSize / 16 // tile memory that a job gets at once
	v3dExtraAt = v3dSpace - 512 // its page
)

var videoCore v3dGPU

type v3dGPU struct {
	on      bool
	failed  bool // it does not start
	busy    bool // somebody waits for it, maybe without the kernel
	drawing bool // the last job
	jobs    uint64
	seen    uint32 // what the core reported since the job began
	extra   uint32 // pieces of tile memory that the job got
	scratch uint64 // a block for them. The first page also takes wrong accesses
	version uint32
	current uint32 // the program whose memory it sees
	spaces  [cardFiles + 1]v3dAddresses
}

// v3dAddresses is what a program sees of the memory. The hardware has one table
// with a single level, whose entries are numbers of pages.
type v3dAddresses struct {
	table  uint64
	next   uint32 // page to look for room from
	warned bool
}

func (a *v3dAddresses) entries() *[v3dSpace]uint32 {
	return (*[v3dSpace]uint32)(unsafe.Pointer(direct(uintptr(a.table))))
}

func (v *v3dGPU) name() string { return "v3d" }

func (v *v3dGPU) scan(object, x, y uint32) bool { return false }

func (v *v3dGPU) call(p *process, c *cardClient, request uint64, w cardWords) (cardWords, uint64) {
	const timedOut = ^uint64(61) // ETIME
	switch request {
	case 0: // SUBMIT_CL
		return w, v.submit(p, c, &w)
	case 1: // WAIT_BO
		b := c.buffer(w[0])
		if b == nil {
			return w, noEntry
		}
		limit := uint64(w[2]) | uint64(w[3])<<32 // nanoseconds
		for start := counter(); b.memory != nil && b.job == v.jobs && v.drawing; {
			if v.poll(); v.busy || v.drawing && !v.late() {
				if (counter()-start)/(frequency()/1000000) >= limit/1000 {
					return w, timedOut
				}
				if p.exited {
					return w, again
				}
				breathe()
				continue
			}
			v.finish()
		}
		return w, 0
	case 2: // CREATE_BO
		return w, v.create(p, c, &w)
	case 3: // MMAP_BO
		if c.buffer(w[0]) == nil {
			return w, noEntry
		}
		w[2], w[3] = 0, w[0] // see mapCard
		return w, 0
	case 4: // GET_PARAM
		value, ok := v.parameter(w[0])
		if !ok {
			return w, invalid
		}
		w[2], w[3] = value, 0
		return w, 0
	case 5: // GET_BO_OFFSET
		b := c.buffer(w[0])
		if b == nil || b.memory.object == 0 {
			return w, noEntry
		}
		w[1] = b.memory.object << 12
		return w, 0
	}
	return w, invalid
}

func (v *v3dGPU) parameter(n uint32) (uint32, bool) {
	places := [...]uintptr{v3dHub + 4, v3dHub + 0xc, v3dHub + 0x10, v3dHub + 0x14, v3dCore, v3dCore + 4, v3dCore + 8}
	const flushes, last = 9, 16
	switch {
	case n < uint32(len(places)):
		v.begin()
		ok := v.start()
		value := uint32(0)
		if ok {
			value = load32(places[n])
		}
		v.end()
		return value, ok
	case n == flushes:
		return 1, true
	}
	return 0, n <= last // things that this driver does not have
}

// begin waits until the GPU has nothing to do and nobody else uses it.
func (v *v3dGPU) begin() {
	for v.busy {
		breathe()
	}
	v.busy = true
	v.finish()
}

func (v *v3dGPU) end() { v.busy = false }

// create gives a program memory that the GPU sees as well. Neither sees the
// caches of the other, so the program gets it without a cache.
func (v *v3dGPU) create(p *process, c *cardClient, w *cardWords) uint64 {
	size := vm.Length(uint64(max(w[0], 1)))
	if size > gpuLargestImage || w[1] != 0 {
		return invalid
	}
	b := c.unused()
	if b == nil {
		return noMemory
	}
	a := &v.spaces[c.number()]
	if a.table == 0 && !a.start(v.scratchMemory()) {
		return noMemory
	}
	pages := uint32(size / pageSize)
	at := a.room(pages)
	if at == 0 {
		return noMemory
	}
	m := p.newShared(size)
	if m == nil {
		return noMemory
	}
	m.uncached = true
	for offset := uint64(0); offset < size; offset += pageSize {
		if page := m.page(offset, p.limit); page != 0 {
			flushData(direct(page), pageSize) // it is empty, but only in the cache
			continue
		}
		m.release()
		return noMemory
	}
	entries := a.entries()
	for i := uint32(0); i < pages; i++ {
		entries[at+i] = v3dValid | uint32(m.peek(uint64(i)*pageSize)>>12)
	}
	flushData(uintptr(unsafe.Pointer(&entries[at])), uintptr(pages)*4)
	a.next = at + pages + 1 // with a hole, to find mistakes
	m.object = c.number()<<24 | at
	*b = cardMemory{memory: m, size: size}
	v.begin()
	if v.current == c.number() {
		v.forgetPages()
	}
	v.end()
	w[2], w[3] = c.handle(b), at<<12
	return 0
}

// scratchMemory is the driver's own.
func (v *v3dGPU) scratchMemory() uint64 {
	if v.scratch == 0 {
		if v.scratch = frames.Block(); v.scratch != 0 {
			clear(physicalMemory(v.scratch, blockSize))
			flushData(direct(uintptr(v.scratch)), blockSize)
		}
	}
	return v.scratch
}

// start makes an empty table. It has to begin at a multiple of its size.
func (a *v3dAddresses) start(scratch uint64) bool {
	const size = v3dTable * blockSize
	if scratch == 0 {
		return false
	}
	at := frames.Run(2*v3dTable - 1)
	if at == 0 {
		return false
	}
	a.table = (at + size - 1) &^ (size - 1)
	for block := at; block < at+(2*v3dTable-1)*blockSize; block += blockSize {
		if block < a.table || block >= a.table+size {
			frames.ReleaseBlock(block)
		}
	}
	clear(physicalMemory(a.table, size))
	for i := uint32(1); i < blockSize/pageSize; i++ { // not the page for wrong accesses
		a.entries()[v3dExtraAt+i] = v3dValid | uint32(scratch>>12) + i
	}
	flushData(direct(uintptr(a.table)), size)
	a.next, a.warned = 256, false // address 0 means none in several places
	return true
}

// room finds adjacent pages that are free, or returns 0.
func (a *v3dAddresses) room(pages uint32) uint32 {
	entries := a.entries()
	for try := 0; try < 2; try++ {
		for at := a.next; at+pages < v3dExtraAt; {
			i := uint32(0)
			for i <= pages && entries[at+i] == 0 {
				i++
			}
			if i > pages {
				return at
			}
			at += i + 1
		}
		a.next = 256
	}
	return 0
}

// forget takes the memory of a buffer from the GPU.
func (v *v3dGPU) forget(m *sharedMemory) {
	number, at := m.object>>24, m.object&(v3dSpace-1)
	a := &v.spaces[number]
	if a.table == 0 {
		return // the program is gone, and so is its table
	}
	v.begin()
	entries := a.entries()
	first := at
	for offset := uint64(0); ; offset += pageSize {
		page := m.peek(offset)
		if page == 0 || at >= v3dExtraAt || entries[at] != v3dValid|uint32(page>>12) {
			break
		}
		entries[at] = 0
		at++
	}
	flushData(uintptr(unsafe.Pointer(&entries[first])), uintptr(at-first)*4)
	if v.current == number {
		v.forgetPages()
	}
	v.end()
}

func (v *v3dGPU) leave(c *cardClient) {
	a := &v.spaces[c.number()]
	if a.table == 0 {
		return
	}
	v.begin()
	if v.current == c.number() {
		v.current = 0
		if v.on {
			store32(v3dHub+0x1200, 0) // nothing translates until the next job
		}
	}
	for i := uint64(0); i < v3dTable; i++ {
		frames.ReleaseBlock(a.table + i*blockSize)
	}
	*a = v3dAddresses{}
	v.end()
}

// settle has the CPUs see what the GPU has drawn.
func (v *v3dGPU) settle(m *sharedMemory, from, to uint64) {
	v.begin()
	v.end()
	for at := from &^ pageMask; at < to; at += pageSize {
		if page := m.peek(at); page != 0 {
			flushData(direct(page), pageSize)
		}
	}
}

// submit has the GPU sort the triangles of a job into tiles, and begin to draw
// these. What one program draws waits for the others.
func (v *v3dGPU) submit(p *process, c *cardClient, w *cardWords) uint64 {
	const flush = 1
	if w[13]&^flush != 0 || w[4]|w[5]|w[6]|w[14] != 0 || w[12] > cardBuffers {
		return invalid
	}
	a := &v.spaces[c.number()]
	if a.table == 0 {
		return invalid
	}
	if count := uint64(w[12]); count != 0 {
		in := p.user(pair(w, 10), count*4, vm.Read)
		if in == nil {
			return badAddress
		}
		var handles [cardBuffers]uint32
		copy(handles[:], unsafe.Slice((*uint32)(unsafe.Pointer(&in[0])), count))
		for _, h := range handles[:count] {
			if c.buffer(h) == nil {
				return noEntry
			}
		}
		v.begin()
		v.jobs++
		for _, h := range handles[:count] {
			if b := c.buffer(h); b != nil {
				b.job = v.jobs
			}
		}
	} else {
		v.begin()
		v.jobs++
	}
	ok := v.start()
	if ok {
		v.use(c.number())
		v.extra, v.seen = 0, 0
		if w[0] != w[1] {
			store32(v3dCore+0x30c, 0) // no tile memory from the job before
			v.dropCaches()
			store32(v3dCore+0x170, w[7]) // tile memory
			store32(v3dCore+0x174, w[8])
			store32(v3dCore+0x15c, w[9]|2) // state of the tiles
			store32(v3dCore+0x160, w[0])
			barrier()
			store32(v3dCore+0x168, w[1]) // begins
			ok = v.wait(v3dBinned)
		}
	}
	if ok {
		v.dropCaches()
		store32(v3dCore+0x164, w[2])
		barrier()
		store32(v3dCore+0x16c, w[3]) // begins
		v.drawing = true
		if w[13]&flush != 0 {
			v.finish()
			v.writeBack()
		}
	}
	v.end()
	if !ok {
		return inputOutput
	}
	return 0
}

// finish waits for the last job.
func (v *v3dGPU) finish() {
	if v.drawing {
		v.wait(v3dRendered)
		v.drawing = false
	}
}

// poll takes the reports of the GPU. There is no interrupt: whoever has a job
// also waits for it.
func (v *v3dGPU) poll() {
	if !v.on {
		return
	}
	pending := load32(v3dCore + v3dPending)
	store32(v3dCore+v3dClear, pending)
	v.seen |= pending
	if pending&v3dStarved != 0 && v.seen&v3dBinned == 0 {
		// One page less than there could be, since the first is for errors.
		if size := uint32(v3dExtra); v.extra < blockSize/v3dExtra-1 {
			v.extra++
			store32(v3dCore+0x308, v3dExtraAt<<12+v.extra*size)
			store32(v3dCore+0x30c, size)
		}
	}
	if v.drawing && v.seen&v3dRendered != 0 && !v.busy {
		v.drawing = false
	}
	if faults := load32(v3dHub + v3dPending); faults&v3dFaults != 0 {
		v.fault(faults)
	}
}

// late would say that a job takes too long. wait does that.
func (v *v3dGPU) late() bool { return false }

// wait returns false if the job does not end. Then the GPU starts again.
func (v *v3dGPU) wait(what uint32) bool {
	start := counter()
	for v.poll(); v.seen&what == 0; v.poll() {
		if !v.on || counter()-start > 2*frequency() {
			v.report("the GPU hangs")
			v.stop()
			return false
		}
		breathe()
	}
	barrier()
	return true
}

// dropCaches makes the GPU read memory again. The second level goes first,
// because the others fill from it.
func (v *v3dGPU) dropCaches() {
	store32(v3dCore+0x30, 1)
	store32(v3dCore+0x24, 0x0f0f0f0f)
}

// writeBack brings what shaders have written to memory.
func (v *v3dGPU) writeBack() {
	store32(v3dCore+0x30, 1<<8)
	v.until(v3dCore+0x30, 1<<8, 0)
	store32(v3dCore+0x30, 2<<1|1)
	v.until(v3dCore+0x30, 1, 0)
}

// until waits a moment for a register.
func (v *v3dGPU) until(register uintptr, mask, value uint32) bool {
	for start := counter(); load32(register)&mask != value; {
		if counter()-start > frequency()/10 {
			return false
		}
		pause()
	}
	return true
}

// use changes to the memory of a program.
func (v *v3dGPU) use(number uint32) {
	if v.current == number {
		return
	}
	v.current = number
	store32(v3dHub+0x1204, uint32(v.spaces[number].table>>12))
	store32(v3dHub+0x1200, v3dTranslate)
	store32(v3dHub+0x1230, 1<<31|uint32(v.scratch>>12)) // for wrong accesses
	store32(v3dHub+0x1000, 1)
	v.forgetPages()
}

// v3dTranslate turns on the MMU with all checks. A wrong access has no effect.
const v3dTranslate = 0x060d0c01

// forgetPages has the GPU read the table again, first into the cache of its
// entries and then into the MMU.
func (v *v3dGPU) forgetPages() {
	if !v.on {
		return
	}
	barrier()
	store32(v3dHub+0x1000, 3)
	v.until(v3dHub+0x1000, 4, 0)
	store32(v3dHub+0x1200, v3dTranslate|1<<2)
	v.until(v3dHub+0x1200, 1<<7, 0)
}

// fault tells the first time that a program has a wrong address.
func (v *v3dGPU) fault(pending uint32) {
	store32(v3dHub+v3dClear, pending)
	status := load32(v3dHub + 0x1200)
	client, at := load32(v3dHub+0x122c)&127, uint64(load32(v3dHub+0x1234))
	if width := load32(v3dHub+0x1238) >> 4 & 15; width > 2 {
		at <<= width - 2
	}
	store32(v3dHub+0x1200, status) // clears it
	a := &v.spaces[v.current]
	if a.warned || a.table == 0 {
		return
	}
	a.warned = true
	printText("graphics: unit ")
	printHex(uint64(client))
	printText(" of the GPU has a wrong address, ")
	printHex(at)
	put('\n')
}

func (v *v3dGPU) report(what string) {
	printText("graphics: ")
	printText(what)
	if v.on {
		printText(", state ")
		for _, at := range [...]uintptr{v3dCore + 0x110, v3dCore + 0x114, v3dCore + v3dPending, v3dCore + 0xf20, v3dHub + v3dPending, v3dHub + 0x1200} {
			printHex(uint64(load32(at)))
			put(' ')
		}
		printHex(uint64(v.seen))
	}
	put('\n')
}

// start turns the GPU on, for the first program that needs it. The firmware
// leaves it in a state that nobody has described.
func (v *v3dGPU) start() bool {
	if v.on || v.failed {
		return v.on
	}
	v.failed = true
	v.reset()
	// Its clock, at full speed.
	property(0x38001, []uint32{v3dClock, 1, 0})
	if fastest := [2]uint32{v3dClock}; property(0x30004, fastest[:]) && fastest[1] != 0 {
		property(0x38002, []uint32{v3dClock, fastest[1], 0})
	}
	store32(v3dState+0x400, 1<<29) // power
	if !v.until(v3dState+0x400, 15, 0) {
		v.report("the GPU gets no power")
		return false
	}
	if !v.restart() {
		v.report("the GPU does not leave its reset")
		return false
	}
	if v.version = load32(v3dHub + 0xc); v.version&0xff != 0x17 {
		v.report("the GPU is an unknown one")
		return false
	}
	v.failed, v.on = false, true
	v.prepare()
	return true
}

// reset holds the reset line for a moment. The top byte is a password.
func (v *v3dGPU) reset() {
	const password, running = 0x5a << 24, 1 << 6
	value := load32(v3dReset)&0xffffff | password
	store32(v3dReset, value&^running)
	for start := counter(); counter()-start < frequency()/100000; {
	}
	store32(v3dReset, value|running)
	load32(v3dReset)
	for start := counter(); counter()-start < frequency()/100000; {
	}
}

// restart goes through the GPU's own sequence.
func (v *v3dGPU) restart() bool {
	store32(v3dState, 4)
	for start := counter(); ; {
		if state := load32(v3dState) & 15; state != 10 && state != 11 {
			return true
		}
		if counter()-start > frequency()/10 {
			return false
		}
	}
}

// prepare sets what a reset forgets.
func (v *v3dGPU) prepare() {
	store32(v3dCore+0x34, 0) // the caches are for all addresses
	store32(v3dCore+0x38, 0xffffffff)
	v.current = 0
	for _, at := range [...]struct {
		block uintptr
		what  uint32
	}{{v3dHub, v3dFaults}, {v3dCore, v3dRendered | v3dBinned | v3dStarved}} {
		// Nobody listens to the interrupt, but the reports need it.
		store32(at.block+v3dClear, 0xffffffff)
		store32(at.block+v3dUnmask, at.what)
	}
}

// stop resets a GPU that hangs. Its next job finds it as new.
func (v *v3dGPU) stop() {
	if !v.on {
		return
	}
	v.restart()
	v.reset()
	v.prepare()
	v.drawing = false
}
