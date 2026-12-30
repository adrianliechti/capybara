//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/buffer"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// The VirtIO controller filters nothing before a driver asks for that, so it
// also receives frames for the MACs of guests.
const (
	netHeader = netstack.VirtIOHeader
	netBuffer = netHeader + 14 + netstack.MTU
	netMAC    = 1 << 5
	// CSUM, GUEST_CSUM, GUEST_TSO4, HOST_TSO4. Without MRG_RXBUF
	// every RX descriptor must hold a full 65562-byte packet.
	netLarge = 1<<0 | 1<<1 | 1<<7 | 1<<11
	netRX    = 65600 // round up to a cache line
	netTX    = 128<<10 - netRX
)

type largePackets struct {
	buffers [queueSize][netRX]byte
	out     [queueSize][netTX]byte
}

type virtioNet struct {
	large    *largePackets
	issued   uint16 // number of TX descriptors issued at least once
	groups   uint64
	combined uint64
	rx, tx   queue // the rings are in kernel data
	packets  *netPackets
	seen     uint16
	pending  uint16

	lastRX          uint64
	recent          uint16
	polling, sparse bool
}

// The payloads occupy a dedicated part of the boot I/O frame. Unlike
// the rings, these pointers use the direct map, so descriptors must
// contain their physical addresses.
type netPackets struct {
	buffers [queueSize][netBuffer]byte
	out     [queueSize][netBuffer]byte
}

var nic virtioNet
var network netstack.Stack

type controller interface {
	netstack.Link
	flush()        // notify the card of any queued sends
	acknowledge()  // the interrupt
	receive() bool // hands frames to lan, and says whether there were any
	filter()       // has it receive what is for the hosts at lan
	printLink()    // link mode and lost frames, if known
}

// link is the network controller, nil without one.
var link controller

func milliseconds() uint64 { return counter() / (frequency() / 1000) }

// Commit the DMA storage before accepting segmentation. Keep small
// machines, small backends and allocation failures on the MTU path.
func (d *virtioNet) features(features uint32) uint32 {
	if features&(netMAC|netLarge) != netMAC|netLarge || frames.Free() < 256<<20 {
		return features &^ netLarge
	}
	size := uint64(unsafe.Sizeof(largePackets{}))
	pa := frames.Run(int((size + blockSize - 1) / blockSize))
	if pa == 0 {
		return features &^ netLarge
	}
	d.large = (*largePackets)(unsafe.Pointer(direct(uintptr(pa))))
	clear(physicalMemory(pa, size))
	return features
}

// A rejected feature set or queue configuration occurs before
// DRIVER_OK. Once the device can use the buffers, keep them pinned.
func (d *virtioNet) discardPackets() {
	if d.large == nil {
		return
	}
	base := uint64(uintptr(unsafe.Pointer(d.large)) - directMap)
	for i := uint64(0); i < uint64(unsafe.Sizeof(*d.large)); i += blockSize {
		if !frames.ReleaseBlock(base + i) {
			panicText("network block not in use")
		}
	}
	d.large = nil
}

func (d *virtioNet) inputSlot(i uint32) []byte {
	if d.large != nil {
		return d.large.buffers[i][:]
	}
	return d.packets.buffers[i][:]
}

func (d *virtioNet) init() string {
	if msg := d.rx.negotiate(1, netMAC|netLarge); msg != "" {
		return msg
	}
	return d.start()
}

// Use enough descriptors for data and ACKs in both directions. Older
// backends can offer smaller rings. Only the receive queue interrupts.
func (q *queue) configureNetwork(number uint16) bool {
	for size := uint16(queueSize); size >= 32; size /= 2 {
		if q.configure(number, size, number == 0) {
			return true
		}
	}
	return false
}

// start goes on once the features are negotiated.
func (d *virtioNet) start() string {
	r := &d.rx
	d.tx.base, d.tx.far = r.base, r.far
	if r.features&netMAC == 0 || !r.configureNetwork(0) || !d.tx.configureNetwork(1) {
		r.fail()
		d.discardPackets()
		return "VirtIO network setup failed"
	}
	lo, hi := r.read(0x100), r.read(0x104)
	mac := netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	for i := range r.size {
		b := d.inputSlot(uint32(i))
		r.desc[i] = descriptor{uint64(uintptr(unsafe.Pointer(&b[0])) - directMap), uint32(len(b)), descWrite, 0}
		r.publish(i)
	}
	r.ready()
	r.notify()
	if r.far == nil {
		enableNetworkIRQ(r.base)
	}
	if msg := attach(d, mac); msg != "" {
		r.fail()
		return msg
	}
	// Parallel senders can fill even a 128-entry ring before their
	// peer drains it. Leave room for the ACKs in the other direction.
	lan.LocalTCPBudget = int(min(r.size, d.tx.size)) << 10
	if d.large != nil {
		// A data descriptor can now hold over 62 KiB. Budget 16 KiB
		// per entry on a local stream. Paced paths still send one
		// packet per descriptor.
		lan.Segments = d
	} else if r.far == nil {
		// MMIO backends without TSO pay for every individual ACK.
		lan.CoalesceTCP = true
	}
	findAddresses()
	waitForAddress(4)
	return ""
}

func (d *virtioNet) filter() {}

func (d *virtioNet) printLink() {
	if d.large != nil {
		printText("VirtIO TCPv4 groups  RX ")
		printNumber(d.combined)
		printText("  TX ")
		printNumber(d.groups)
		put(10)
	}
}

func (d *virtioNet) SendSegments(header, first, second []byte, mss int) bool {
	if d.large == nil || link != d || wifiCarries() || len(header) != 54 ||
		mss <= 0 || mss > netstack.MTU-40 || netHeader+len(header)+len(first)+len(second) > netTX {
		return false
	}
	slot, ok := d.reserve()
	if !ok {
		return false
	}
	out := d.large.out[slot][:]
	netstack.VirtIOTCP(out[:netHeader], mss)
	n := netHeader + buffer.Copy(out[netHeader:], header)
	n += buffer.Copy(out[n:], first)
	n += buffer.Copy(out[n:], second)
	d.groups++
	d.enqueue(slot, out[:n])
	return true
}

func (d *virtioNet) Send(frame []byte) bool {
	if len(frame) > netBuffer-netHeader {
		return false
	}
	slot, ok := d.reserve()
	if !ok {
		return false
	}
	// The small packet buffer always has an empty offload header.
	out := &d.packets.out[slot]
	buffer.Copy(out[netHeader:], frame)
	d.enqueue(slot, out[:netHeader+len(frame)])
	return true
}

// Each send after the first ringful consumes one used entry. The
// device may complete out of order. Use the returned ID, never the
// position of the used entry, to find the reusable DMA buffer.
func (d *virtioNet) reserve() (uint16, bool) {
	t := &d.tx
	if t.base == 0 {
		return 0, false
	}
	if d.issued < t.size {
		id := d.issued
		d.issued++
		return id, true
	}
	// A full queue can mean the peer needs us to drain our own RX.
	// Give the slot up to a millisecond, then drop this frame.
	if t.avail.index-t.completed() >= t.size {
		d.flush()
		start := counter()
		for t.avail.index-t.completed() >= t.size {
			if d.rx.completed() != d.seen || counter()-start > frequency()/1000 {
				return 0, false
			}
		}
	}
	barrier()
	id := t.used.ring[(t.avail.index-t.size)%t.size].id
	if id >= uint32(t.size) {
		t.fail()
		return 0, false
	}
	return uint16(id), true
}

func (d *virtioNet) enqueue(slot uint16, b []byte) {
	t := &d.tx
	t.desc[slot] = descriptor{uint64(uintptr(unsafe.Pointer(&b[0])) - directMap), uint32(len(b)), 0, 0}
	t.publish(slot)
	d.pending++
	// Bound the delay even on a long run of sends. Never leave more
	// than half of a small ring waiting for a notification.
	if !batchSends || d.pending >= min(32, t.size/2) {
		d.flush()
	}
}

// A call to Write or a bounded pass over incoming frames can fill
// several descriptors. The kernel lock keeps the link stable across
// each batch. Outside a batch the device is notified immediately.
var batchSends bool

func finishSends() {
	batchSends = false
	if link != nil {
		link.flush()
	}
}

func (d *virtioNet) flush() {
	if d.pending != 0 {
		d.pending = 0
		d.tx.notify()
	}
}

// Service RX from the scheduler and the idle shell, never from an
// asynchronous handler. Limit each pass so traffic cannot starve the user process.
func serviceNetwork() {
	if link == nil {
		network.Poll(milliseconds()) // loopback still has deferred accepts
		return
	}
	c := thisCPU() // only CPU 0 gets the interrupt
	if c.irqs&irqNetwork != 0 {
		// Lower the line before looking at the ring. A frame that arrives
		// after this raises it again.
		c.irqs &^= irqNetwork
		link.acknowledge()
	}
	batchSends = true
	lan.PollMicros(system.nanoseconds(counter()) / 1000)
	received := link.receive()
	finishSends()
	if received && nicPolled {
		nicLastRX = counter()
	}
	if lan.Waiting() || received {
		handOut(c)
	}
}

// handOut delivers frames, and wakes the CPUs of those that wait for them.
func handOut(c *processor) {
	lan.Exchange()
	for _, p := range processes {
		if p != nil && p.cpu != int(c.index) && p.wanted() {
			p.kick()
		}
	}
}

func (d *virtioNet) acknowledge() {
	r := &d.rx
	if r.base == 0 {
		return
	}
	if pending := r.read(interruptStatus); pending != 0 {
		r.write(interruptAck, pending)
	}
}

// A busy MMIO queue can cost two register accesses per interrupt.
// Switch to short timer-driven polls only after sustained traffic.
// CPU 0 starts this from step so there is always a timer to poll it.
func (d *virtioNet) moderate() {
	r := &d.rx
	if d.polling || r.base == 0 || r.far != nil || counter()-d.lastRX >= frequency()/4000 {
		return
	}
	// With one packet per descriptor, sustained short batches can
	// still cause an interrupt on nearly every packet.
	if d.large == nil && d.recent < 16 ||
		d.large != nil && (d.recent < r.size/2 || r.completed()-d.seen < r.size/8) {
		return
	}
	d.polling = true
	d.sparse = false
	r.avail.flags = 1 // VRING_AVAIL_F_NO_INTERRUPT
	barrier()
}

// Restore interrupts after 250 us of quiet or on short isolated
// batches. A request followed by a single ACK should not keep two
// peers polling for each other.
// Recheck after publishing the flags so no completion can go unnoticed
// between the last look at the ring and enabling notifications.
func (d *virtioNet) rxEnd() uint16 {
	r := &d.rx
	end := r.completed()
	n := end - d.seen
	if r.far != nil || n == 0 && !d.polling {
		return end
	}
	now := counter()
	gap := now - d.lastRX
	quiet := gap >= frequency()/4000
	short := n <= 2 && gap >= frequency()/20000
	isolated := n == 1 && d.large != nil || short
	if d.polling && (n == 0 && quiet || isolated && d.sparse) {
		d.polling = false
		r.avail.flags = 0
		barrier()
		end = r.completed()
		n = end - d.seen
	}
	if n != 0 {
		if quiet || short || d.large != nil && n <= 2 {
			d.recent = 0
		}
		d.recent = min(r.size, d.recent+n)
		d.lastRX = now
		d.sparse = isolated
	}
	return end
}

func (d *virtioNet) receive() bool {
	r := &d.rx
	if r.base == 0 || d.tx.base == 0 {
		d.polling = false
		return false
	}
	end := d.rxEnd()
	if end == d.seen {
		return false
	}
	barrier()
	if end-d.seen > r.size {
		d.polling = false
		r.fail()
		return false
	}
	// Incoming ACKs can release a whole window of data. Coalesce the
	// notifications for these packets and for our own ACKs. All
	// descriptors are published immediately and none stay pending
	// after this bounded receive pass.
	lan.BeginInput()
	for d.seen != end {
		used := r.used.ring[d.seen%r.size]
		if used.id >= uint32(r.size) {
			lan.EndInput()
			d.flush()
			d.polling = false
			r.fail()
			return false
		}
		b := d.inputSlot(used.id)
		if used.length >= netHeader && used.length <= uint32(len(b)) {
			if d.large != nil {
				if b[1] != 0 {
					d.combined++
				}
				lan.InputVirtIO(b[:used.length])
			} else {
				lan.Input(b[netHeader:used.length])
			}
		}
		r.publish(uint16(used.id))
		d.seen++
	}
	lan.EndInput()
	r.notify()
	return true
}

func printIP(addr netstack.IP) {
	for i := 24; i >= 0; i -= 8 {
		if i != 24 {
			put('.')
		}
		printNumber(uint64(byte(addr >> i)))
	}
}

func printNetwork() {
	if !network.Up() {
		printText("network offline\n")
		if link != nil && !wifiCarries() {
			link.printLink()
		}
		return
	}
	if wifiCarries() {
		printText("wlan0  ")
	} else {
		printText("eth0  ")
	}
	printMAC(network.MAC)
	printText("  mtu 1500\nIPv4  ")
	printAddress(&network)
	printText("  DNS ")
	printIP(network.DNS)
	printText("\nRX ")
	printNumber(network.Received)
	printText("  TX ")
	printNumber(network.Sent)
	printText("  dropped ")
	printNumber(network.Dropped)
	printText("  TCP retransmits ")
	printNumber(network.Retransmits)
	put('\n')
	if !wifiCarries() {
		link.printLink()
	}
	printGuestAddresses()
}

// The utility only gets stdout and stderr. What it writes goes to this buffer
// for the console, or to a file, which only a successful command commits.
func networkCommand(cmd, arg, file []byte) {
	if string(cmd) == "net" || !network.Up() {
		printNetwork()
		return
	}
	saving := len(file) != 0
	var volume *fs.Volume
	if saving {
		if volume, file = volumeOf(file); volume == nil {
			printError(fs.NoVolume)
			return
		}
		if err := volume.Create(file, false); err != fs.OK {
			printError(err)
			return
		}
		cmd = []byte("save")
	}
	runTool(cmd, arg, volume)
}

// The physical console runs one foreground utility at a time. Status
// reports also work when there is no network address.
func runTool(cmd, arg []byte, volume *fs.Volume) {
	saving := volume != nil
	p := launch(nil, nil, cmd, arg)
	if p == nil {
		if saving {
			volume.Abort()
		}
		return
	}
	p.saving = volume
	for foreground = p; !p.exited; {
		step()
	}
	foreground = nil
	code, size := p.exitCode, p.output
	p.remove()
	if code != 0 {
		if saving {
			volume.Abort()
		}
		return
	}
	if saving {
		c := thisCPU()
		c.away = true
		err := volume.Commit()
		c.away = false
		if err != fs.OK {
			printError(err)
			return
		}
		printText("saved ")
		printNumber(uint64(size))
		printText(" bytes\n")
		return
	}
	data := download[:size]
	for _, ch := range data {
		putRemote(ch)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' {
		put('\n')
	}
}

// Do not interpret terminal control sequences in network responses.
func putRemote(ch byte) {
	if ch == '\n' || ch == '\t' || ch >= 32 && ch < 127 {
		put(ch)
	} else if ch != '\r' {
		put('.')
	}
}
