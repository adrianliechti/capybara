//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// QEMU's user network on the virt machine. The QEMU command line pins
// both the subnet and the gateway/DNS addresses. No DHCP server is needed.
const (
	netHeader = 12 // modern virtio_net_hdr, including num_buffers
	netBuffer = netHeader + 14 + netstack.MTU
	netMAC    = 1 << 5
)

type virtioNet struct {
	rx, tx  queue
	buffers [queueSize][netBuffer]byte
	out     [queueSize][netBuffer]byte
	seen    uint16
}

var nic virtioNet
var network netstack.Stack

// link is the network controller, nil without one.
var link interface {
	netstack.Link
	acknowledge()  // the interrupt
	receive() bool // hands frames to the network, and says whether there were any
}

func milliseconds() uint64 { return counter() / (frequency() / 1000) }

func attachSockets() bool {
	size := maxSockets * unsafe.Sizeof(netstack.Socket{})
	memory := frames.Run(int((size + blockSize - 1) / blockSize))
	if memory == 0 {
		return false
	}
	b := physicalMemory(memory, uint64(size))
	clear(b)
	network.Attach(unsafe.Slice((*netstack.Socket)(unsafe.Pointer(&b[0])), maxSockets))
	return true
}

func (d *virtioNet) init() string {
	r := &d.rx
	if msg := r.negotiate(1, netMAC); msg != "" {
		return msg
	}
	d.tx.base = r.base
	if r.features&netMAC == 0 || !r.configure(0, queueSize, true) || !d.tx.configure(1, queueSize, false) {
		r.fail()
		return "VirtIO network setup failed"
	}
	lo, hi := r.read(0x100), r.read(0x104)
	cfg := netstack.Config{
		MAC:     netstack.MAC{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)},
		Address: 0x0a00020f, Mask: 0xffffff00, Gateway: 0x0a000202, DNS: 0x0a000203,
	}
	for i := range d.buffers {
		r.desc[i] = descriptor{uint64(uintptr(unsafe.Pointer(&d.buffers[i]))), netBuffer, descWrite, 0}
		r.publish(uint16(i))
	}
	r.ready()
	r.notify()
	enableNetworkIRQ(r.base)
	seed := uint32(counter())
	randomBytes(unsafe.Slice((*byte)(unsafe.Pointer(&seed)), 4))
	if !attachSockets() {
		r.fail()
		return "no memory for the network"
	}
	link = d
	network.Init(d, cfg, seed)
	return ""
}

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
	out := &d.out[slot]
	copy(out[netHeader:], frame)
	t.desc[slot] = descriptor{uint64(uintptr(unsafe.Pointer(out))), uint32(netHeader + len(frame)), 0, 0}
	t.publish(slot)
	t.notify()
	return true
}

// Service RX from the scheduler and the idle shell, never from an
// asynchronous handler. Limit each pass so traffic cannot starve the user process.
func serviceNetwork() {
	if link == nil {
		return
	}
	c := thisCPU() // only CPU 0 gets the interrupt
	if c.irqs&irqNetwork != 0 {
		// Lower the line before looking at the ring. A frame that arrives
		// after this raises it again.
		c.irqs &^= irqNetwork
		link.acknowledge()
	}
	network.Poll(milliseconds())
	if !link.receive() {
		return
	}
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
	if end == nic.seen {
		return false
	}
	barrier()
	if end-nic.seen > queueSize {
		r.fail()
		return false
	}
	for nic.seen != end {
		used := r.used.ring[nic.seen%queueSize]
		if used.id >= queueSize {
			r.fail()
			return false
		}
		if used.length >= netHeader && used.length <= netBuffer {
			network.Input(nic.buffers[used.id][netHeader:used.length])
		}
		r.publish(uint16(used.id))
		nic.seen++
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
	printText("eth0  ")
	const digits = "0123456789abcdef"
	for i, b := range network.MAC {
		if i != 0 {
			put(':')
		}
		put(digits[b>>4])
		put(digits[b&15])
	}
	printText("  mtu 1500\nIPv4  ")
	printIP(network.Address)
	put('/')
	bits := uint64(0)
	for mask := network.Mask; mask != 0; mask <<= 1 {
		bits++
	}
	printNumber(bits)
	printText("  gateway ")
	printIP(network.Gateway)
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
}

// The utility only gets stdout and stderr. What it writes goes to this buffer
// for the console, or to a file, which only a successful command commits.
var download [fs.MaxSize]byte

func printError(err fs.Result) {
	printText("error: ")
	printText(err.String())
	put('\n')
}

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
