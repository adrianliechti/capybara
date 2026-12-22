//go:build baremetal

package main

import (
	"unsafe"

	"wingman-os/internal/fs"
	"wingman-os/internal/netstack"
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
	out     [netBuffer]byte
	seen    uint16
}

var nic virtioNet
var network netstack.Stack

func (d *virtioNet) init() string {
	r := &d.rx
	if msg := r.negotiate(1, netMAC); msg != "" {
		return msg
	}
	d.tx.base = r.base
	if r.features&netMAC == 0 || !r.configure(0, queueSize, true) || !d.tx.configure(1, 8, false) {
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
	r.write(queueNotify, 0)
	// Virt machine MMIO slot i uses SPI 16+i, INTID 48+i.
	id := 48 + (r.base-virtioBase)/0x200
	enableSPI(id)
	seed := uint32(counter())
	randomBytes(unsafe.Slice((*byte)(unsafe.Pointer(&seed)), 4))
	network.Init(d, cfg, seed)
	return ""
}

func (d *virtioNet) Send(frame []byte) bool {
	if len(frame) > netBuffer-netHeader || d.tx.base == 0 {
		return false
	}
	// No checksum or segmentation offload. The zero header is permanent.
	copy(d.out[netHeader:], frame)
	d.tx.desc[0] = descriptor{uint64(uintptr(unsafe.Pointer(&d.out))), uint32(netHeader + len(frame)), 0, 0}
	_, ok := d.tx.submit()
	return ok
}

// Service RX from the scheduler and the idle shell, never from an
// asynchronous handler. Limit each pass so traffic cannot starve EL0.
func serviceNetwork() {
	r := &nic.rx
	if r.base == 0 || nic.tx.base == 0 {
		return
	}
	if pending := r.read(interruptStatus); pending != 0 {
		r.write(interruptAck, pending)
	}
	network.Poll(counter() / (frequency() / 1000))
	end := r.completed()
	if end == nic.seen {
		return
	}
	barrier()
	if end-nic.seen > queueSize {
		r.fail()
		return
	}
	for nic.seen != end {
		used := r.used.ring[nic.seen%queueSize]
		if used.id >= queueSize {
			r.fail()
			return
		}
		if used.length >= netHeader && used.length <= netBuffer {
			network.Input(nic.buffers[used.id][netHeader:used.length])
		}
		r.publish(uint16(used.id))
		nic.seen++
	}
	r.write(queueNotify, 0)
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
	printText("/24  gateway ")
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

// EL0 only gets stdout and stderr. Only a successful command can
// replace a file, via the same WFS1 commit as the shell's write command.
var download [fs.MaxSize]byte

func networkCommand(cmd, arg, file []byte) {
	if string(cmd) == "net" || !network.Up() {
		printNetwork()
		return
	}
	if !runUser(false, cmd, arg) || guest.exitCode != 0 {
		return
	}
	data := download[:guest.output]
	if len(file) == 0 {
		for _, ch := range data {
			putRemote(ch)
		}
		if len(data) == 0 || data[len(data)-1] != '\n' {
			put('\n')
		}
		return
	}
	if err := volume.Write(file, data, false); err != fs.OK {
		printText("error: ")
		printText(err.String())
		put('\n')
		return
	}
	printText("saved ")
	printNumber(uint64(len(data)))
	printText(" bytes\n")
}

// Do not interpret terminal control sequences in network responses.
func putRemote(ch byte) {
	if ch == '\n' || ch == '\t' || ch >= 32 && ch < 127 {
		put(ch)
	} else if ch != '\r' {
		put('.')
	}
}
