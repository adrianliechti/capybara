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
	netHeader = 12 // modern virtio_net_hdr, including num_buffers
	netBuffer = netHeader + 14 + netstack.MTU
	netMAC    = 1 << 5
)

type virtioNet struct {
	rx, tx  queue // the rings are in kernel data
	packets *netPackets
	seen    uint16
	pending uint16

	lastRX          uint64
	recent          uint16
	polling, single bool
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

func (d *virtioNet) init() string {
	if msg := d.rx.negotiate(1, netMAC); msg != "" {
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
		return "VirtIO network setup failed"
	}
	lo, hi := r.read(0x100), r.read(0x104)
	mac := netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	for i := range r.size {
		r.desc[i] = descriptor{uint64(uintptr(unsafe.Pointer(&d.packets.buffers[i])) - directMap), netBuffer, descWrite, 0}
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
	findAddresses()
	waitForAddress(4)
	return ""
}

func (d *virtioNet) filter() {}

func (d *virtioNet) printLink() {}

func (d *virtioNet) Send(frame []byte) bool {
	if len(frame) > netBuffer-netHeader || d.tx.base == 0 {
		return false
	}
	// The device completes frames in ring order. A full queue can mean
	// the peer needs us to drain our own receive ring. Give the slot
	// up to a millisecond, then drop this frame and keep the NIC alive.
	t := &d.tx
	if t.avail.index-t.completed() >= t.size {
		d.flush()
		start := counter()
		for t.avail.index-t.completed() >= t.size {
			if d.rx.completed() != d.seen || counter()-start > frequency()/1000 {
				return false
			}
		}
	}
	slot := t.avail.index % t.size
	// No checksum or segmentation offload. The zero header is permanent.
	out := &d.packets.out[slot]
	buffer.Copy(out[netHeader:], frame)
	t.desc[slot] = descriptor{uint64(uintptr(unsafe.Pointer(out)) - directMap), uint32(netHeader + len(frame)), 0, 0}
	t.publish(slot)
	d.pending++
	// Bound the delay even on a long run of sends. Never leave more
	// than half of a small ring waiting for a notification.
	if !batchSends || d.pending >= min(32, t.size/2) {
		d.flush()
	}
	return true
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
	if d.polling || r.base == 0 || r.far != nil || d.recent < r.size/2 ||
		r.completed()-d.seen < r.size/8 || counter()-d.lastRX >= frequency()/4000 {
		return
	}
	d.polling = true
	d.single = false
	r.avail.flags = 1 // VRING_AVAIL_F_NO_INTERRUPT
	barrier()
}

// Restore interrupts after a quiet 250 us or two singleton batches.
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
	quiet := now-d.lastRX >= frequency()/4000
	if d.polling && (n == 0 && quiet || n == 1 && d.single) {
		d.polling = false
		r.avail.flags = 0
		barrier()
		end = r.completed()
		n = end - d.seen
	}
	if n != 0 {
		if quiet || n <= 2 {
			d.recent = 0
		}
		d.recent = min(r.size, d.recent+n)
		d.lastRX = now
		d.single = n == 1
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
		if used.length >= netHeader && used.length <= netBuffer {
			lan.Input(d.packets.buffers[used.id][netHeader:used.length])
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
