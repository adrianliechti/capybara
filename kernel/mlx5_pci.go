//go:build baremetal && pcmlx5

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/mlx5"
)

func supportsConnectX(id uint32) bool { return id == mlx5.DeviceID }

var connectX connectXNIC

type connectXNIC struct {
	mlx5.Device
	regs adapterBus
}

type adapterBus struct {
	base  uintptr
	pci   uintptr
	pages [mlx5.MaxBlocks]uint64
	used  int
}

// ConnectX has big-endian registers, descriptors and doorbells on
// both supported little-endian architectures.

func flipWord(x uint32) uint32 {
	x = x<<16 | x>>16
	return x<<8&0xff00ff00 | x>>8&0x00ff00ff
}
func (b *adapterBus) Read(off uint32) uint32 {
	return flipWord(load32(b.base + uintptr(off)))
}
func (b *adapterBus) Write(off, value uint32) {
	store32(b.base+uintptr(off), flipWord(value))
}
func (b *adapterBus) Ring(off uint32, value uint64) {
	*(*uint64)(unsafe.Pointer(b.base + uintptr(off))) = uint64(flipWord(uint32(value)))<<32 | uint64(flipWord(uint32(value>>32)))
}

// DMA buffers are coherent, ordinary RAM. On amd64 aligned assembly
// loads and stores already give acquire and release ordering. Retain
// the full barriers around MMIO on both architectures.
func (*adapterBus) Publish(p *byte, v uint32) {
	if archName != "amd64" {
		barrier()
	}
	store32(uintptr(unsafe.Pointer(p)), flipWord(v))
}
func (*adapterBus) Observe(p *byte) uint32 {
	v := load32(uintptr(unsafe.Pointer(p)))
	if archName != "amd64" {
		barrier()
	}
	return flipWord(v)
}
func (*adapterBus) Barrier()       { barrier() }
func (*adapterBus) Millis() uint64 { return milliseconds() }
func (r *adapterBus) Block() (uint64, []byte) {
	if r.used == len(r.pages) {
		return 0, nil
	}
	pa := frames.Block()
	if pa == 0 {
		return 0, nil
	}
	r.pages[r.used] = pa
	r.used++
	b := physicalMemory(pa, blockSize)
	clear(b)
	return pa, b
}

func logConnectX() {
	f := connectX.Last
	printText("ConnectX command ")
	printHex(uint64(f.Op))
	printText(" delivery ")
	printHex(uint64(f.Delivery))
	printText(" status ")
	printHex(uint64(f.Status))
	printText(" syndrome ")
	printHex(uint64(f.Syndrome))
	put('\n')
}

func startConnectX(d pciDevice) string {
	n := &connectX
	b := &n.regs
	b.base = d.registers(0x10, 32<<20)
	if b.base == 0 {
		return "no ConnectX registers"
	}
	b.pci = uintptr(d)
	d.master()
	why := n.Start(b)

	if why == "" && !connectXInfo {
		why = n.OpenQueues(connectXCheck)
	}
	if why != "" {
		logConnectX()
	} else {
		why = n.run()
		if why == "" {
			if connectXInfo {
				if !n.stop() {
					return "ConnectX inspection cleanup failed"
				}
				return "ConnectX inspection complete, no packet queues"
			}
			if connectXCheck {
				return "ConnectX offline queues ready"
			}
			return ""
		}
		logConnectX()
	}
	n.stop()
	return why
}

func stopConnectX() {
	if connectX.regs.pci != 0 {
		link = nil
		connectX.stop()
	}
}

// Leave the buffers pinned if firmware might still have an outstanding
// command. Disable bus mastering and read back the PCI command register
// before returning any memory to the allocator.
func (n *connectXNIC) stop() bool {
	b := &n.regs
	d := pciDevice(b.pci)
	clean := b.used == 0 || n.Stop() == ""
	if !clean {
		logConnectX()
	}
	d.write(4, d.read(4)&0xffff&^4)
	barrier()
	if d.read(4)&4 != 0 {
		clean = false
	}
	b.pci = 0
	if clean {
		for _, pa := range b.pages[:b.used] {
			frames.ReleaseBlock(pa)
		}
		b.used = 0
	}
	return clean
}

func (n *connectXNIC) printSpeed() string {
	rate, why := n.LinkMbps()
	if why != "" {
		printText(", speed query failed")
	} else if rate != 0 {
		printText(", ")
		printNumber(uint64(rate))
		printText(" Mbit/s")
	} else {
		printText(", speed unknown")
	}
	return why
}

func (n *connectXNIC) printLink() {
	printText("ConnectX-6 Lx firmware ")
	printNumber(uint64(uint16(n.Revision)))
	put('.')
	printNumber(uint64(n.Revision >> 16))
	put('.')
	printNumber(uint64(n.Build))
	printText(", link ")
	if up, msg := n.Link(); msg != "" {
		printText(msg)
	} else if up {
		printText("up")
		if !connectXInfo {
			n.printSpeed()
		}
	} else {
		printText("down")
	}
	sent, got := n.Counts()
	printText(", sent ")
	printNumber(uint64(sent))
	printText(", received ")
	printNumber(uint64(got))
	printText(", dropped ")
	printNumber(n.Dropped)
	put('\n')
	if n.Error != "" {
		printText(n.Error)
		put(' ')
		printHex(uint64(n.Detail))
		put('\n')
	}
}
