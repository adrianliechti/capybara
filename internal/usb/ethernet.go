package usb

// Ethernet is a CDC-ECM adapter, with a pair of bulk endpoints. Keep RX and
// TX independent because receiving a frame can trigger an immediate ARP or
// ICMP reply.
type Ethernet struct {
	device *Device
	MAC    [6]byte
	rx, tx [2048]byte
}

func (e *Ethernet) Init(d *Device) bool {
	if d == nil || d.kind != ecm {
		return false
	}
	e.device = d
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
}

func validMAC(mac [6]byte) bool {
	return mac[0]&1 == 0 && mac != [6]byte{}
}

// LinkUp is always true: CDC-ECM link notifications use an optional
// interrupt endpoint.
func (*Ethernet) LinkUp() bool { return true }

func (e *Ethernet) Send(frame []byte) bool {
	if len(frame) < 14 || len(frame) > 1514 {
		return false
	}
	d := e.device
	if d.Host.Transfer(d, &d.Out, frame, true) != len(frame) {
		d.clear(&d.Out)
		return false
	}
	// ECM delimits frames with a short packet. Send a ZLP for exact
	// multiples of the endpoint's maximum packet size.
	if len(frame)&(int(d.Out.Packet)-1) == 0 {
		return d.Host.Transfer(d, &d.Out, nil, true) == 0
	}
	return true
}

// Receive borrows the completed packet until the next call.
func (e *Ethernet) Receive() []byte {
	d := e.device
	n := d.Host.Transfer(d, &d.In, e.rx[:], false)
	if n < 14 || n > 1514 {
		return nil
	}
	return e.rx[:n]
}
