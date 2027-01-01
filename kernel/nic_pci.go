//go:build baremetal

package main

import "unsafe"

// pcNIC is a controller of a PC that one of the drivers knows.
type pcNIC struct {
	name     string
	kind     byte
	realtek  bool
	virtio   bool
	connectx bool
}

// recognize takes the two numbers of a PCI device. Those of Intel are in groups
// that a driver treats alike, see e1000.go.
func recognizeNIC(vendor, device uint32) (n pcNIC) {
	switch vendor {
	case virtioVendor:
		if device == 0x1000 || device == 0x1041 {
			n = pcNIC{name: "VirtIO network", virtio: true}
		}
	case 0x15b3:
		if supportsConnectX(device) {
			n = pcNIC{name: "ConnectX-6 Lx", connectx: true}
		}
	case 0x8086:
		switch device {
		case 0x10d3, 0x10f6:
			n = pcNIC{name: "Intel 82574L", kind: intelPlain}
		case 0x150c:
			n = pcNIC{name: "Intel 82583V", kind: intelPlain}
		case 0x1502, 0x1503:
			n = pcNIC{name: "Intel 82579", kind: intelChipset}
		case 0x153a, 0x153b:
			n = pcNIC{name: "Intel I217", kind: intelChipset}
		case 0x155a, 0x1559, 0x15a0, 0x15a1, 0x15a2, 0x15a3:
			n = pcNIC{name: "Intel I218", kind: intelChipset}
		case 0x156f, 0x1570, 0x15b7, 0x15b8, 0x15b9, 0x15bb, 0x15bc, 0x15bd, 0x15be,
			0x15d6, 0x15d7, 0x15d8, 0x15df, 0x15e0, 0x15e1, 0x15e2, 0x15e3,
			0x15f4, 0x15f5, 0x15f9, 0x15fa, 0x15fb, 0x15fc,
			0x0d4c, 0x0d4d, 0x0d4e, 0x0d4f, 0x0d53, 0x0d55, 0x0dc5, 0x0dc6,
			0x1a1c, 0x1a1d, 0x1a1e, 0x1a1f, 0x550a, 0x550b, 0x550c, 0x550d, 0x550e, 0x550f, 0x5510, 0x5511,
			0x57a0, 0x57a1, 0x57b3, 0x57b4, 0x57b5, 0x57b6, 0x57b7, 0x57b8, 0x57b9, 0x57ba:
			n = pcNIC{name: "Intel I219", kind: intelNewChipset}
		case 0x10c9:
			n = pcNIC{name: "Intel 82576", kind: intelQueues}
		case 0x1521:
			n = pcNIC{name: "Intel I350", kind: intelQueues}
		case 0x1539:
			n = pcNIC{name: "Intel I211", kind: intelQueues}
		case 0x1533, 0x157b:
			n = pcNIC{name: "Intel I210", kind: intelNewQueues}
		case 0x15f2, 0x15f3, 0x0d9f, 0x5502:
			n = pcNIC{name: "Intel I225", kind: intelNewQueues}
		case 0x125b, 0x125c, 0x125d:
			n = pcNIC{name: "Intel I226", kind: intelNewQueues}
		}
	case 0x10ec:
		switch device {
		case 0x8168, 0x8161:
			n = pcNIC{name: "Realtek RTL8111/8168", realtek: true}
		case 0x8139: // in the mode C+, which only the emulator is likely to have
			n = pcNIC{name: "Realtek RTL8139", kind: realtekOld, realtek: true}
		}
	}
	return n
}

var (
	pcNICName string
)

// startPCINIC takes the first controller that is connected, or just the first.
func startPCINIC() string {
	chosen, model, base := pciDevice(0), pcNIC{}, uintptr(0)
	for _, d := range pciDevices() {
		if d.class() != pciEthernet {
			continue
		}
		n := recognizeNIC(d.vendor(), d.read(0)>>16)
		if connectXInfo && !n.connectx {
			continue
		}
		if n.name == "" {
			printText("no driver for the network controller ")
			printID(d.vendor())
			put(':')
			printID(d.read(0) >> 16)
			put('\n')
			continue
		}
		if n.virtio {
			// There is one in a virtual machine, where the link is always up.
			chosen, model = d, n
			break
		}
		if n.connectx {
			if chosen == 0 {
				chosen, model = d, n
			}
			continue
		}
		at := d.firstMemory(128 << 10)
		if at == 0 {
			continue
		}
		linked := !n.realtek && load32(at+e1000Status)&2 != 0 || n.realtek && load32(at+realtekLink)&2 != 0
		if chosen == 0 || linked {
			chosen, model, base = d, n, at
		}
		if linked {
			break
		}
	}
	if chosen == 0 {
		return "no supported network controller"
	}
	pcNICName = model.name
	if model.virtio {
		return startVirtIONIC(chosen)
	}
	if model.connectx {
		return startConnectX(chosen)
	}
	memory := frames.Block()
	if memory == 0 {
		return "no memory for the network"
	}
	clear(physicalMemory(memory, blockSize))
	chosen.master()
	// Look at the rings of a real Realtek as well, until one has shown that its
	// interrupts arrive.
	nicPolled = !chosen.networkInterrupt() || model.realtek && model.kind != realtekOld
	var problem string
	if model.realtek {
		chosen.keepAwake()
		chosen.readMore()
		problem = realtek.start(model.kind, base, memory)
	} else {
		problem = intel.start(model.kind, base, memory)
	}
	if problem != "" {
		link = nil
		printText(model.name)
		printText(": ")
		return problem
	}
	findAddresses()
	waitForAddress(4)
	return ""
}

func printID(n uint32) {
	for shift := 12; shift >= 0; shift -= 4 {
		put("0123456789abcdef"[n>>shift&15])
	}
}

// firstMemory returns the registers at the first address that is not one of
// ports.
func (d pciDevice) firstMemory(size uintptr) uintptr {
	for bar := uintptr(0x10); bar < 0x28; bar += 4 {
		value := d.read(bar)
		if value != 0 && value&1 == 0 {
			return d.registers(bar, size)
		}
	}
	return 0
}

// keepAwake turns off the sleep of the device's link (ASPM), with which some
// controllers have trouble.
func (d pciDevice) keepAwake() {
	if at := d.capability(pciExpress); at != 0 {
		d.write(at+0x10, d.read(at+0x10)&0xfffc)
	}
}

// readMore lets the device ask for 4 KiB of memory at once, as Linux does for
// Realtek's. It must not bypass the caches or change the order of its accesses,
// since the drivers rely on both.
func (d pciDevice) readMore() {
	if at := d.capability(pciExpress); at != 0 {
		d.write(at+8, d.read(at+8)&0xffff&^(7<<12|1<<11|1<<4)|5<<12)
	}
}

// Leave room for several receive windows in the same DMA block.
// The RTL8139 in C+ mode allows at most 64 descriptors per ring.
// Publish at least twice per ring even in a long burst.
const (
	nicMaxRx    = 512
	nicTxFrames = 64
	nicBurst    = nicTxFrames / 2
	nicBuffer   = 2048
	nicTx       = nicMaxRx * 16 // the receive ring starts at zero
	nicIn       = 0x10000
	nicOut      = nicIn + nicMaxRx*nicBuffer
)

var _ [nicIn - (nicTx + nicTxFrames*16)]byte
var _ [blockSize - (nicOut + nicTxFrames*nicBuffer)]byte

type nicRings struct {
	base     uintptr
	memory   uint64
	rx       [][2]uint64
	tx       *[nicTxFrames][2]uint64
	in       *[nicMaxRx][nicBuffer]byte
	out      *[nicTxFrames][nicBuffer]byte
	rxi, txi uint32
	pending  uint32 // descriptors awaiting a transmit notification
}

func (d *nicRings) place(base uintptr, memory uint64, receive int) {
	pages := unsafe.Pointer(direct(uintptr(memory)))
	*d = nicRings{
		base: base, memory: memory,
		rx:  (*[nicMaxRx][2]uint64)(pages)[:receive],
		tx:  (*[nicTxFrames][2]uint64)(unsafe.Add(pages, nicTx)),
		in:  (*[nicMaxRx][nicBuffer]byte)(unsafe.Add(pages, nicIn)),
		out: (*[nicTxFrames][nicBuffer]byte)(unsafe.Add(pages, nicOut)),
	}
}
