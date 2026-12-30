package mlx5

// Command opcodes for the Ethernet objects of a single physical function.
const (
	makeKey        = 0x200
	dropKey        = 0x202
	makeEQ         = 0x301
	dropEQ         = 0x302
	makeCQ         = 0x400
	dropCQ         = 0x401
	allocPD        = 0x800
	freePD         = 0x801
	allocUAR       = 0x802
	freeUAR        = 0x803
	allocDomain    = 0x816
	freeDomain     = 0x817
	makeTIR        = 0x900
	dropTIR        = 0x902
	makeSQ         = 0x904
	changeSQ       = 0x905
	dropSQ         = 0x906
	makeRQ         = 0x908
	changeRQ       = 0x909
	dropRQ         = 0x90a
	makeTIS        = 0x912
	dropTIS        = 0x914
	flowRoot       = 0x92f
	makeTable      = 0x930
	dropTable      = 0x931
	makeGroup      = 0x933
	dropGroup      = 0x934
	setRule        = 0x936
	deleteRule     = 0x938
	queryPortState = 0x750
	modifyVPort    = 0x755
)

// The first DMA block holds the rings, their doorbell records and the
// packets. Use ordinary 4 KiB pages, 64-byte completions and one send
// block per frame. Leave a gap between the doorbell records.
const (
	header     = 0x110 // followed by physical page addresses
	logRing    = 8
	slots      = 1 << logRing
	logEvents  = 7
	events     = 1 << logEvents
	packetSize = 2048

	eqBase      = queues
	rxCQ        = eqBase + events*64
	txCQ        = rxCQ + slots*64
	rxWQ        = txCQ + slots*64
	txWQ        = rxWQ + slots*16
	rxDB        = txWQ + slots*64
	txDB        = rxDB + 64
	rxDone      = txDB + 64
	txDone      = rxDone + 64
	packets     = rxDB + page
	packetBytes = 2 * slots * packetSize
	keyTag      = 0x31
)

// Record each object when it is created. Identifier zero is valid.
// Releasing in reverse order respects the hardware dependencies even
// when initialization stopped before any traffic was possible.
type object struct {
	remove uint16
	id     uint32
}

// A Queue owns an independent pair of work and completion rings,
// its own doorbell page and a memory key limited to its packet buffers.
// A single CPU services each pair. Only the control CPU runs firmware
// commands or polls the function's event queue.
type Queue struct {
	dataPath
	io               Bus
	dma              []byte
	phys             uint64
	uar, key, tx, rx uint32
	logBF            byte
	active, loopback bool
}

const MaxQueues = 4

type queuesState struct {
	Queue
	owned                     [17 + 9*(MaxQueues-1)]object
	used                      int
	pd, domain, tis, rxDomain uint32
	eq, table, loopGroup      uint32
	extras                    [MaxQueues - 1]*Queue
	next                      int
	blockedLoopback           bool
	logAddresses, inlineMode  byte
	lastEvent                 uint32
}

func (d *Device) create(in []byte, remove uint16) (uint32, string) {
	if d.used == len(d.owned) {
		return 0, "too many device objects"
	}
	out, msg := d.execute(in, 16)
	if msg != "" {
		return 0, msg
	}
	id := get32(out[8:]) & 0xffffff
	d.owned[d.used] = object{remove, id}
	d.used++
	return id, ""
}

func (d *Device) release() string {
	d.active = false
	for _, q := range d.extras {
		if q != nil {
			q.active = false
		}
	}
	for d.used > 0 {
		obj := d.owned[d.used-1]
		var in []byte
		switch obj.remove {
		case flowRoot:
			in = d.request(flowRoot, 1, 64)
		case deleteRule, dropGroup, dropTable:
			in = d.request(obj.remove, 0, 64)
			put32(in[20:], d.table)
			if obj.remove == deleteRule {
				put32(in[32:], obj.id)
			}
			if obj.remove == dropGroup {
				put32(in[24:], obj.id)
			}
		default:
			in = d.request(obj.remove, 0, 16)
			put32(in[8:], obj.id)
		}
		if _, msg := d.execute(in, 16); msg != "" {
			return msg
		}
		d.used--
	}
	return ""
}

// Map just the two packet arrays, with local read/write permission in
// the driver's protection domain. Queue addresses start at virtual zero.
func (d *Device) packetKey(q *Queue) string {
	const pages = packetBytes / page
	in := d.request(makeKey, 0, header+8*pages)
	spec := in[16:]
	spec[2] = 0x0d // local write and read, memory translation table
	put32(spec[4:], 0xffffff00|keyTag)
	put32(spec[12:], d.pd)
	put64(spec[24:], packetBytes)
	put32(spec[52:], pages/2)
	spec[59] = 12
	put32(in[96:], pages/2)
	for i := range pages {
		put64(in[header+i*8:], q.phys+packets+uint64(i*page))
	}
	id, msg := d.create(in, dropKey)
	q.key = id<<8 | keyTag
	return msg
}

func (d *Device) ringRequest(q *Queue, op uint16, at, size int) []byte {
	in := d.request(op, 0, header+size/page*8)
	for i := range size / page {
		put64(in[header+i*8:], q.phys+uint64(at+i*page))
	}
	return in
}

func (d *Device) eventQueue() string {
	for i := range events {
		d.mem[eqBase+64*i+63] = 1
	}
	in := d.ringRequest(&d.Queue, makeEQ, eqBase, events*64)
	put32(in[16+12:], logEvents<<24|d.uar)
	// One unarmed event queue, polled for firmware page requests.
	put64(in[0x58:], 1<<11)
	var msg string
	d.eq, msg = d.create(in, dropEQ)
	return msg
}

func (d *Device) completionQueue(q *Queue, at, door int) (uint32, string) {
	for i := range slots {
		q.dma[at+64*i+63] = 0xf1
	}
	in := d.ringRequest(q, makeCQ, at, slots*64)
	ctx := in[16:]
	put32(ctx[12:], logRing<<24|q.uar)
	put32(ctx[20:], d.eq)
	put64(ctx[56:], q.phys+uint64(door))
	return d.create(in, dropCQ)
}

func (d *Device) workQueue(q *Queue, send bool, tis uint32) string {
	base, stride, door, done, db := rxWQ, 4, rxDB, rxCQ, rxDone
	makeQ, change, drop := uint16(makeRQ), uint16(changeRQ), uint16(dropRQ)
	if send {
		base, stride, door, done, db = txWQ, 6, txDB, txCQ, txDone
		makeQ, change, drop = makeSQ, changeSQ, dropSQ
	}
	cq, msg := d.completionQueue(q, done, db)
	if msg != "" {
		return msg
	}
	in := d.ringRequest(q, makeQ, base, slots<<stride)
	ctx := in[32:]
	put32(ctx[8:], cq)
	if send {
		ctx[0] = d.inlineMode
		put16(ctx[32:], 1)
		put32(ctx[44:], tis)
	} else {
		ctx[0] = 0x10 // keep any VLAN tag in the frame
	}
	wq := ctx[48:]
	wq[0] = 0x10 // cyclic
	put32(wq[8:], d.pd)
	if send { // reserved for an RQ
		put32(wq[12:], q.uar)
	}
	put64(wq[16:], q.phys+uint64(door))
	wq[33], wq[35] = byte(stride), logRing
	id, msg := d.create(in, drop)
	if msg != "" {
		return msg
	}
	if send {
		q.tx = id
	} else {
		q.rx = id
	}
	in = d.request(change, 0, header)
	put32(in[8:], id)
	in[33] = 0x10 // reset to ready
	_, msg = d.execute(in, 16)
	return msg
}

func (d *Device) target(q *Queue) (uint32, string) {
	in := d.request(makeTIR, 0, 0x110)
	put32(in[32+28:], q.rx)
	put32(in[32+36:], d.rxDomain)
	return d.create(in, dropTIR)
}

func (d *Device) rule(index, group, tir uint32, src [6]byte) string {
	in := d.request(setRule, 0, 0x348)
	put32(in[20:], d.table)
	put32(in[32:], index)
	put32(in[64+4:], group)
	put16(in[64+14:], 4) // forward
	put32(in[64+16:], 1)
	copy(in[128:], src[:])
	put32(in[0x340:], 2<<24|tir)
	if _, msg := d.create(in, deleteRule); msg != "" {
		return msg
	}
	d.owned[d.used-1].id = index
	return ""
}

// Ordinary operation needs one receive rule. In an offline test,
// reserve higher-priority slots for steering each pair by source MAC.
// This includes broadcasts such as the initial ARP request.
func (d *Device) route(loopback bool) string {
	d.rxDomain = d.domain
	if loopback {
		// A sender and receiver in the same domain suppress self delivery.
		id, msg := d.create(d.request(allocDomain, 0, 16), freeDomain)
		if msg != "" {
			return msg
		}
		d.rxDomain = id
	}
	tir, msg := d.target(&d.Queue)
	if msg != "" {
		return msg
	}
	in := d.request(makeTable, 0, 64)
	in[27] = 3
	d.table, msg = d.create(in, dropTable)
	if msg != "" {
		return msg
	}
	var index uint32
	if loopback {
		index = 2 * (MaxQueues - 1)
		in = d.request(makeGroup, 0, 1024)
		put32(in[20:], d.table)
		put32(in[36:], index-1)
		in[63] = 1 // match outer headers
		for i := 0; i < 6; i++ {
			in[64+i] = 255
		}
		d.loopGroup, msg = d.create(in, dropGroup)
		if msg != "" {
			return msg
		}
	}
	in = d.request(makeGroup, 0, 1024)
	put32(in[20:], d.table)
	put32(in[28:], index)
	put32(in[36:], index)
	group, msg := d.create(in, dropGroup)
	if msg != "" {
		return msg
	}
	if msg = d.rule(index, group, tir, [6]byte{}); msg != "" {
		return msg
	}
	in = d.request(flowRoot, 0, 64)
	put32(in[20:], d.table)
	_, msg = d.create(in, flowRoot)
	return msg
}

func (d *Device) OpenQueues(loopback bool) string {
	if !d.initialized || d.used != 0 {
		return "bad device state"
	}
	if loopback {
		up, why := d.Link()
		if why != "" {
			return why
		}
		if up || d.blockedLoopback {
			return "loopback needs an isolated port"
		}
	}
	if d.inlineMode > 1 {
		return "unsupported inline header requirement"
	}
	d.io, d.dma, d.phys = d.bus, d.mem, d.base
	var msg string
	if d.uar, msg = d.create(d.request(allocUAR, 0, 16), freeUAR); msg != "" {
		return msg
	}
	if d.uar >= 8192 {
		return "doorbell outside BAR"
	}
	if d.pd, msg = d.create(d.request(allocPD, 0, 16), freePD); msg != "" {
		return msg
	}
	if d.domain, msg = d.create(d.request(allocDomain, 0, 16), freeDomain); msg != "" {
		return msg
	}
	if msg = d.packetKey(&d.Queue); msg != "" {
		return msg
	}
	if msg = d.eventQueue(); msg != "" {
		return msg
	}
	in := d.request(makeTIS, 0, 0xc0)
	put32(in[32+36:], d.domain)
	d.tis, msg = d.create(in, dropTIS)
	if msg != "" {
		return msg
	}
	if msg = d.workQueue(&d.Queue, false, 0); msg != "" {
		return msg
	}
	if msg = d.workQueue(&d.Queue, true, d.tis); msg != "" {
		return msg
	}
	if msg = d.route(loopback); msg != "" {
		return msg
	}
	d.postBuffers()
	if msg = d.addresses(false, nil); msg != "" {
		return msg
	}
	if msg = d.addresses(true, nil); msg != "" {
		return msg
	}
	d.loopback = loopback
	d.active = true
	return ""
}

// The permanent address is distinct from the list of addresses the
// port currently accepts. Use exact filters for the host, its guests
// and broadcast. Leave promiscuous mode off.
func (d *Device) addresses(broadcast bool, guests [][6]byte) string {
	n := 1 + len(guests)
	if n > maxMessage/8-64 || n > 1<<d.logAddresses {
		return "too many Ethernet addresses"
	}
	in := d.request(modifyVPort, 0, 0x200+8*n)
	put32(in[12:], 4)
	put16(in[0x1f2:], uint16(n))
	if broadcast {
		in[0x1f0] = 1
		for i := range 6 {
			in[0x202+i] = 0xff
		}
	} else {
		copy(in[0x202:], d.MAC[:])
		for i := range guests {
			copy(in[0x20a+8*i:], guests[i][:])
		}
	}
	_, msg := d.execute(in, 16)
	return msg
}

func (d *Device) SetGuests(guests [][6]byte) string {
	if !d.active {
		return "ConnectX offline"
	}
	return d.addresses(false, guests)
}

// AddLoopback creates a dedicated test queue for two station addresses.
// The caller sets up all queues on one CPU before starting the workers.
// Stop tears down the entire function after all workers have joined.
func (d *Device) AddLoopback(q *Queue, a, b [6]byte) string {
	if !d.active || !d.loopback || q == nil || q.io != nil || d.next >= len(d.extras) ||
		a == b || (a[0]|b[0])&1 != 0 {
		return "invalid loopback queue"
	}
	phys, mem := d.bus.Block()
	if phys == 0 || phys&(blockSize-1) != 0 || len(mem) != blockSize {
		return "no queue memory"
	}
	q.io, q.phys, q.dma = d.bus, phys, mem
	q.logBF, q.Checksums = d.logBF, d.Checksums
	var msg string
	if q.uar, msg = d.create(d.request(allocUAR, 0, 16), freeUAR); msg != "" {
		return msg
	}
	if q.uar >= 8192 {
		return "doorbell outside BAR"
	}
	if msg = d.packetKey(q); msg != "" {
		return msg
	}
	if msg = d.workQueue(q, false, 0); msg != "" {
		return msg
	}
	if msg = d.workQueue(q, true, d.tis); msg != "" {
		return msg
	}
	tir, msg := d.target(q)
	if msg != "" {
		return msg
	}
	if msg = d.rule(uint32(2*d.next), d.loopGroup, tir, a); msg != "" {
		return msg
	}
	if msg = d.rule(uint32(2*d.next+1), d.loopGroup, tir, b); msg != "" {
		return msg
	}
	q.postBuffers()
	q.active, q.loopback = true, true
	d.extras[d.next] = q
	d.next++
	return ""
}
