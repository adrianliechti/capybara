package usb

// Ethernet accepts CDC-ECM adapters and the SMSC LAN9514 Ethernet function
// on a Pi 2. Both use a pair of bulk endpoints. Keep RX and TX independent
// because receiving a frame can trigger an immediate ARP or ICMP reply.
type Ethernet struct {
	device *Device
	MAC    [6]byte
	half   bool
	rx, tx [2048]byte
}

func (e *Ethernet) Init(d *Device, boardMAC [6]byte) bool {
	if d == nil {
		return false
	}
	e.device = d
	switch d.kind {
	case ecm:
		// CDC Ethernet functional descriptors carry the index of a UTF-16
		// string containing 12 hexadecimal characters.
		b := e.tx[:26]
		if d.macString == 0 || d.controlTransfer(0x80, 6, 0x300|uint16(d.macString), 0x409, b) != len(b) ||
			b[0] != 26 || b[1] != 3 {
			return false
		}
		e.MAC = [6]byte{}
		for i := 0; i < 12; i++ {
			v := b[2+i*2]
			if b[3+i*2] != 0 {
				return false
			}
			switch {
			case v >= '0' && v <= '9':
				v -= '0'
			case v|32 >= 'a' && v|32 <= 'f':
				v = (v | 32) - 'a' + 10
			default:
				return false
			}
			e.MAC[i/2] = e.MAC[i/2]<<4 | v
		}
		// Accept directed and broadcast packets, including DHCP offers.
		return validMAC(e.MAC) && d.controlTransfer(0x21, 0x43, 0x0c, uint16(d.control), nil) == 0
	case lan95:
		e.MAC = boardMAC
		return e.initLAN()
	}
	return false
}

func validMAC(mac [6]byte) bool {
	return mac[0]&1 == 0 && mac != [6]byte{}
}

func le32(b []byte) uint32 { return uint32(word(b)) | uint32(word(b[2:]))<<16 }

func put32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

// LAN95xx vendor requests carry one little-endian register at wIndex.
func (e *Ethernet) write(reg uint16, value uint32) bool {
	put32(e.tx[:], value)
	return e.device.controlTransfer(0x40, 0xa0, 0, reg, e.tx[:4]) == 4
}
func (e *Ethernet) read(reg uint16) (uint32, bool) {
	if e.device.controlTransfer(0xc0, 0xa1, 0, reg, e.tx[:4]) != 4 {
		return 0, false
	}
	return le32(e.tx[:]), true
}

func (e *Ethernet) initLAN() bool {
	const hw = 0x14
	if !e.write(hw, 1<<3) { // Lite reset
		return false
	}
	for i := 0; i < 100; i++ {
		e.device.Host.Delay(2)
		v, ok := e.read(hw)
		if !ok {
			return false
		}
		if v&8 != 0 {
			continue
		}
		// Single-frame transfers, no RX offset, NAK when empty.
		if !e.write(hw, (v&^(3<<9|1<<5|1<<1))|1<<12) {
			return false
		}
		if !validMAC(e.MAC) {
			lo, ok1 := e.read(0x108)
			hi, ok2 := e.read(0x104)
			e.MAC = [6]byte{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
			if !ok1 || !ok2 || !validMAC(e.MAC) {
				return false
			}
		}
		return e.write(0x108, le32(e.MAC[:])) && e.write(0x104, uint32(word(e.MAC[4:]))) &&
			e.write(0x24, 0x01110000) && // link, activity and speed LEDs
			e.write(0x130, 0) && // no checksum offload
			e.write(0x100, 1<<20|1<<3|1<<2) && // MAC full duplex, TX and RX
			e.write(0x10, 1<<2) // TX FIFO on
	}
	return false
}

// The LAN9514's internal PHY has address 1. MII_ADDR bit 0 is cleared by
// the chip when MII_DATA is valid. Each register access is a USB request.
func (e *Ethernet) phy(reg uint32) (uint32, bool) {
	if !e.write(0x114, 1<<11|reg<<6|1) {
		return 0, false
	}
	for i := 0; i < 8; i++ {
		addr, ok := e.read(0x114)
		if !ok {
			break
		}
		if addr&1 == 0 {
			return e.read(0x118)
		}
	}
	return 0, false
}

func (e *Ethernet) LinkUp() bool {
	if e.device.kind == ecm {
		// CDC-ECM link notifications use an optional interrupt endpoint.
		return true
	}
	// The basic status register latches a previous link loss. Re-read
	// it if necessary, then use the negotiated duplex setting.
	state, ok := e.phy(1)
	if ok && state&4 == 0 {
		state, ok = e.phy(1)
	}
	if !ok || state&4 == 0 || state == 0xffff {
		return false
	}
	if mode, ok := e.phy(31); ok && mode&(1<<12) != 0 {
		half := mode&(1<<4) == 0
		if half != e.half {
			flags := uint32(1 << 20) // full duplex
			if half {
				flags = 1 << 23 // suppress local echo
			}
			if !e.write(0x100, flags|1<<3|1<<2) {
				return false
			}
			e.half = half
		}
	}
	return true
}

func (e *Ethernet) Send(frame []byte) bool {
	if len(frame) < 14 || len(frame) > 1514 {
		return false
	}
	d := e.device
	if d.kind == lan95 {
		// TX command A (first and last segment) followed by command B.
		put32(e.tx[:], 0x3000|uint32(len(frame)))
		put32(e.tx[4:], uint32(len(frame)))
		copy(e.tx[8:], frame)
		frame = e.tx[:8+len(frame)]
	}
	if d.Host.Transfer(d, &d.Out, frame) != len(frame) {
		return false
	}
	// ECM delimits frames with a short packet. Send a ZLP for exact
	// multiples of the endpoint's maximum packet size.
	if d.kind == ecm && len(frame)&(int(d.Out.Packet)-1) == 0 {
		return d.Host.Transfer(d, &d.Out, nil) == 0
	}
	return true
}

// Receive borrows the completed packet until the next call.
func (e *Ethernet) Receive() []byte {
	d := e.device
	n := d.Host.Transfer(d, &d.In, e.rx[:])
	if n < 14 || n > len(e.rx) {
		return nil
	}
	b := e.rx[:n]
	if d.kind == lan95 {
		status := le32(b)
		size := int(status >> 16 & 0x3fff)
		if status&(1<<15) != 0 || size < 18 || size != n-4 {
			return nil
		}
		b = b[4 : n-4] // omit RX status and Ethernet FCS
	}
	if len(b) > 1514 {
		return nil
	}
	return b
}
