//go:build baremetal

package main

import (
	"unsafe"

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
	rx, tx  queue // the rings stay identity mapped
	packets *netPackets
	seen    uint16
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
	acknowledge()  // the interrupt
	receive() bool // hands frames to lan, and says whether there were any
	filter()       // has it receive what is for the hosts at lan
	printLosses()  // of received frames, if it counts them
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

// start goes on once the features are negotiated.
func (d *virtioNet) start() string {
	r := &d.rx
	d.tx.base, d.tx.far = r.base, r.far
	if r.features&netMAC == 0 || !r.configure(0, queueSize, true) || !d.tx.configure(1, queueSize, false) {
		r.fail()
		return "VirtIO network setup failed"
	}
	lo, hi := r.read(0x100), r.read(0x104)
	mac := netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	for i := range d.packets.buffers {
		r.desc[i] = descriptor{uint64(uintptr(unsafe.Pointer(&d.packets.buffers[i])) - directMap), netBuffer, descWrite, 0}
		r.publish(uint16(i))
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
	findAddresses()
	waitForAddress(4)
	return ""
}

func (d *virtioNet) filter() {}

func (d *virtioNet) printLosses() {}

func (d *virtioNet) Send(frame []byte) bool {
	if len(frame) > netBuffer-netHeader || d.tx.base == 0 {
		return false
	}
	// The device takes frames in the order of the ring and completes them
	// that way too. Wait only for the slot that this frame goes into.
	t := &d.tx
	if !t.await(t.avail.index - queueSize + 1) {
		return false
	}
	slot := t.avail.index % queueSize
	// No checksum or segmentation offload. The zero header is permanent.
	out := &d.packets.out[slot]
	copy(out[netHeader:], frame)
	t.desc[slot] = descriptor{uint64(uintptr(unsafe.Pointer(out)) - directMap), uint32(netHeader + len(frame)), 0, 0}
	t.publish(slot)
	t.notify()
	return true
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
	lan.Poll(milliseconds())
	received := link.receive()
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

func (d *virtioNet) receive() bool {
	r := &d.rx
	if r.base == 0 || d.tx.base == 0 {
		return false
	}
	end := r.completed()
	if end == d.seen {
		return false
	}
	barrier()
	if end-d.seen > queueSize {
		r.fail()
		return false
	}
	for d.seen != end {
		used := r.used.ring[d.seen%queueSize]
		if used.id >= queueSize {
			r.fail()
			return false
		}
		if used.length >= netHeader && used.length <= netBuffer {
			lan.Input(d.packets.buffers[used.id][netHeader:used.length])
		}
		r.publish(uint16(used.id))
		d.seen++
	}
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
		link.printLosses()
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
