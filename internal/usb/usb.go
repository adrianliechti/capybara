// Package usb implements a small polled USB 2 host. Memory is fixed at boot.
// The controller owns DMA buffers and copies completed input before returning.
package usb

type Speed byte

const (
	Disconnected Speed = iota
	Full
	Low
	High
)

const (
	Again     = -1 // no input available yet
	Failed    = -2
	Bulk      = 2
	Interrupt = 3
)

type Request struct {
	Type, Code   byte
	Value, Index uint16
}

func (r Request) Encode(dst []byte, length int) {
	dst[0], dst[1] = r.Type, r.Code
	dst[2], dst[3] = byte(r.Value), byte(r.Value>>8)
	dst[4], dst[5] = byte(r.Index), byte(r.Index>>8)
	dst[6], dst[7] = byte(length), byte(length>>8)
}

type Endpoint struct {
	Address, Type, Interval byte
	Packet                  uint16
	Toggle                  bool
}

// A controller assigns an address (or xHCI slot), configures the selected
// endpoints and transfers one request at a time per endpoint. Transfer on
// an IN endpoint must return Again promptly while the device is idle.
type Controller interface {
	Delay(ms uint32)
	Connected(port byte) (present, changed bool)
	Reset(port byte) Speed
	Release(*Device)
	Address(*Device) bool
	Control(*Device, Request, []byte) int
	Configure(*Device) bool
	Transfer(*Device, *Endpoint, []byte) int
}

type Device struct {
	Host                                         Controller
	Parent                                       *Device
	Port, Address                                byte
	Speed                                        Speed
	Packet                                       uint16
	Vendor, Product                              uint16
	Ports, Think                                 byte
	kind, config, iface, alt, control, macString byte
	In, Out                                      Endpoint
	bitmap                                       bool
}

// Translator locates the upstream high-speed hub responsible for a
// full/low-speed device, including one behind another full-speed hub.
func (d *Device) Translator() (*Device, byte) {
	if d.Speed != High {
		for d.Parent != nil {
			if d.Parent.Speed == High {
				return d.Parent, d.Port
			}
			d = d.Parent
		}
	}
	return nil, 0
}

type rootHub struct {
	host  Controller
	ports byte
}

type Bus struct {
	roots              [2]rootHub
	nextScan           uint32
	devices            [16]Device
	Count, Errors      int
	Keyboard, Ethernet *Device
	HID                KeyboardStats
	keys               Keyboard
	report             [64]byte
	next, nextProbe    uint32
	lastIRQ            uint32
	scratch            [1024]byte
}

const (
	hub = iota + 1
	keyboard
	lan95
	ecm
)

func word(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }

func (d *Device) controlTransfer(typ, code byte, value, index uint16, data []byte) int {
	return d.Host.Control(d, Request{typ, code, value, index}, data)
}

func (d *Device) get(kind, index byte, buf []byte) bool {
	return d.controlTransfer(0x80, 6, uint16(kind)<<8|uint16(index), 0, buf) == len(buf)
}

// Scan enumerates the root ports and remembers them for keyboard hotplug.
func (b *Bus) Scan(h Controller, ports byte) {
	if ports == 0 || ports > 32 {
		b.Errors++
		return
	}
	for i := range b.roots {
		if b.roots[i].host == nil {
			b.roots[i] = rootHub{h, ports}
			for p := byte(1); p <= ports; p++ {
				b.scanPort(h, nil, p, false)
			}
			return
		}
	}
	b.Errors++
}

func (b *Bus) attach(h Controller, parent *Device, port byte, speed Speed) {
	for i := range b.devices {
		d := &b.devices[i]
		if d.Host != nil {
			continue
		}
		b.Count++
		*d = Device{Host: h, Parent: parent, Port: port, Address: byte(i + 1), Speed: speed, Packet: 8}
		if speed == High {
			d.Packet = 64
		}
		if !b.enumerate(d) {
			d.Ports = 0
			b.Errors++
		}
		return
	}
	b.Errors++
}

func (b *Bus) enumerate(d *Device) bool {
	buf := b.scratch[:]
	if !d.Host.Address(d) || !d.get(1, 0, buf[:8]) || buf[0] < 18 || buf[1] != 1 {
		return false
	}
	if d.Speed == High && buf[7] != 64 || d.Speed == Low && buf[7] != 8 {
		return false
	}
	switch buf[7] {
	case 8, 16, 32, 64:
		d.Packet = uint16(buf[7])
	default:
		return false
	}
	if !d.get(1, 0, buf[:18]) {
		return false
	}
	d.Vendor, d.Product = word(buf[8:]), word(buf[10:])
	// A network device may advertise RNDIS first and CDC-ECM second.
	count := min(int(buf[17]), 4)
	for i := 0; i < count; i++ {
		if !d.get(2, byte(i), buf[:9]) || buf[1] != 2 {
			return false
		}
		n := int(word(buf[2:]))
		if n < 9 || n > len(buf) {
			continue
		}
		if !d.get(2, byte(i), buf[:n]) {
			return false
		}
		if d.selectConfig(buf[:n]) {
			break
		}
	}
	if d.kind == 0 {
		return true
	}
	if d.controlTransfer(0, 9, uint16(d.config), 0, nil) != 0 {
		return false
	}
	d.Host.Delay(5)
	if d.alt != 0 && d.controlTransfer(1, 11, uint16(d.alt), uint16(d.iface), nil) != 0 {
		return false
	}
	if d.kind == hub {
		if d.controlTransfer(0xa0, 6, 0x2900, 0, buf[:7]) != 7 || buf[1] != 0x29 || buf[2] == 0 {
			return false
		}
		d.Ports = min(buf[2], byte(15))
		d.Think = byte(word(buf[3:])>>5) & 3
	}
	if !d.Host.Configure(d) {
		return false
	}
	switch d.kind {
	case hub:
		return b.scanHub(d, uint32(buf[5])*2)
	case keyboard:
		if b.Keyboard == nil {
			if !d.configureKeyboard(buf) {
				return false
			}
			b.Keyboard = d
		}
	case lan95, ecm:
		if b.Ethernet == nil {
			b.Ethernet = d
		}
	}
	return true
}

// selectConfig walks descriptor boundaries, keeping endpoints on the same
// interface and alternate setting. Ignore report-only (non-boot) keyboards.
func (d *Device) selectConfig(buf []byte) bool {
	if len(buf) < 9 || buf[0] != 9 || buf[1] != 2 || int(word(buf[2:])) != len(buf) || buf[5] == 0 {
		return false
	}
	d.config = buf[5]
	var kind, iface, alt byte
	var in, out Endpoint
	cdc := false
	for i := 9; i < len(buf); {
		n := int(buf[i])
		if n < 2 || n > len(buf)-i {
			return false
		}
		desc := buf[i : i+n]
		i += n
		switch desc[1] {
		case 4: // interface
			if n < 9 {
				return false
			}
			kind, iface, alt = 0, desc[2], desc[3]
			in, out = Endpoint{}, Endpoint{}
			switch {
			case desc[5] == 9 && alt == 0:
				d.kind, d.iface = hub, iface
				return true
			case desc[5] == 3 && desc[6] == 1 && desc[7] == 1 && alt == 0:
				kind = keyboard
			case d.Vendor == 0x0424 && (d.Product == 0xec00 || d.Product == 0x9500) && alt == 0:
				kind = lan95
			case desc[5] == 2 && desc[6] == 6:
				cdc = true
				d.control = iface
			case desc[5] == 10 && cdc:
				kind = ecm
			}
		case 0x24:
			if cdc && n >= 4 && desc[2] == 0x0f {
				d.macString = desc[3]
			}
		case 5: // endpoint
			if n < 7 || kind == 0 {
				continue
			}
			ep := Endpoint{Address: desc[2], Type: desc[3] & 3, Packet: word(desc[4:]) & 0x7ff, Interval: desc[6]}
			if ep.Address&0x70 != 0 || ep.Address&15 == 0 || ep.Packet == 0 || ep.Packet > 512 {
				continue
			}
			if kind == keyboard {
				if ep.Type == Interrupt && ep.Address&128 != 0 && ep.Packet >= 8 && ep.Packet <= 64 {
					d.kind, d.iface, d.In = kind, iface, ep
					return true
				}
			} else if ep.Type == Bulk && validBulk(d.Speed, ep.Packet) {
				if ep.Address&128 != 0 {
					in = ep
				} else {
					out = ep
				}
				if in.Packet != 0 && out.Packet != 0 {
					d.kind, d.iface, d.alt, d.In, d.Out = kind, iface, alt, in, out
					return true
				}
			}
		}
	}
	return false
}

// Bulk endpoints use a single 512-byte packet size at high speed and
// powers of two from 8 to 64 at full speed. Low speed has no bulk pipes.
func validBulk(speed Speed, packet uint16) bool {
	return speed == High && packet == 512 ||
		speed == Full && packet >= 8 && packet <= 64 && packet&(packet-1) == 0
}

func (b *Bus) scanHub(d *Device, powerMS uint32) bool {
	for port := uint16(1); port <= uint16(d.Ports); port++ {
		d.controlTransfer(0x23, 3, 8, port, nil) // PORT_POWER
	}
	d.Host.Delay(max(powerMS, 100) + 100)
	for port := byte(1); port <= d.Ports; port++ {
		b.scanPort(d.Host, d, port, false)
	}
	return true
}

// Root ports use controller registers. A downstream port uses hub class
// transfers, including the Pi 2's built-in high-speed hub.
func (b *Bus) connected(h Controller, parent *Device, port byte) (present, changed bool) {
	if parent == nil {
		return h.Connected(port)
	}
	buf := b.scratch[:4]
	if parent.controlTransfer(0xa3, 0, 0, uint16(port), buf) != 4 {
		return false, false
	}
	return buf[0]&1 != 0, buf[2]&1 != 0
}

func (b *Bus) scanPort(h Controller, parent *Device, port byte, hot bool) {
	var previous *Device
	if hot {
		for i := range b.devices {
			d := &b.devices[i]
			if d.Port == port && d.Parent == parent && d.Host == h {
				if d.Ports != 0 || d == b.Ethernet {
					return // never reset a working hub or network adapter
				}
				previous = d
				break
			}
		}
	}
	present, changed := b.connected(h, parent, port)
	if previous != nil {
		if present && !changed {
			return
		}
		// An unsupported or failed device may have been replaced with
		// a keyboard. Reclaim the slot only after a port change.
		b.release(previous)
	}
	if !present {
		return
	}
	if hot {
		h.Delay(100) // connection debounce
	}
	var speed Speed
	if parent == nil {
		speed = h.Reset(port)
	} else {
		speed = b.resetHubPort(parent, uint16(port))
	}
	if speed == Disconnected {
		b.Errors++
		return
	}
	b.attach(h, parent, port, speed)
}

func (b *Bus) release(d *Device) {
	d.Host.Release(d)
	*d = Device{}
	b.Count--
}

func (b *Bus) resetHubPort(d *Device, port uint16) Speed {
	d.controlTransfer(0x23, 1, 16, port, nil) // C_PORT_CONNECTION
	if d.controlTransfer(0x23, 3, 4, port, nil) != 0 {
		return Disconnected
	}
	buf := b.scratch[:4]
	for attempt := 0; attempt < 20; attempt++ {
		d.Host.Delay(10)
		if d.controlTransfer(0xa3, 0, 0, port, buf) != 4 {
			break
		}
		status := word(buf)
		if status&0x13 != 3 {
			continue
		}
		d.controlTransfer(0x23, 1, 20, port, nil) // C_PORT_RESET
		d.Host.Delay(20)
		if status&(1<<9) != 0 {
			return Low
		}
		if status&(1<<10) != 0 {
			return High
		}
		return Full
	}
	return Disconnected
}

// Only the keyboard is replaceable at runtime. The network device and
// topology stay fixed, preserving active DMA and the current DHCP lease.
func (b *Bus) checkKeyboard() {
	if d := b.Keyboard; d != nil {
		if present, changed := b.connected(d.Host, d.Parent, d.Port); present && !changed {
			return
		}
		b.release(d)
		b.Keyboard = nil
		b.keys = Keyboard{}
		b.HID = KeyboardStats{}
	}
	for _, r := range b.roots {
		for p := byte(1); p <= r.ports && b.Keyboard == nil; p++ {
			b.scanPort(r.host, nil, p, true)
		}
	}
	for i := range b.devices {
		d := &b.devices[i]
		for p := byte(1); p <= d.Ports && b.Keyboard == nil; p++ {
			b.scanPort(d.Host, d, p, true)
		}
	}
}

// PollKeys is called from the shell loop. The HID interrupt endpoint can
// return NAK indefinitely when the keyboard is idle.
func (b *Bus) PollKeys(now uint32, feed func(byte)) {
	if int32(now-b.nextScan) >= 0 {
		b.nextScan = now + 500
		b.checkKeyboard()
		if b.Keyboard == nil || b.HID.Polls == 0 {
			b.next = now
			b.nextProbe = now + 1500
		}
	}
	d := b.Keyboard
	if d == nil {
		return
	}
	if int32(now-b.next) >= 0 {
		interval := uint32(d.In.Interval)
		if d.Speed == High {
			interval = (1 << (min(max(interval, 1), 11) - 1)) / 8
		}
		if b.HID.Control {
			interval = 12
		}
		b.next = now + max(interval, 1)
		b.pollKeyboard(now, feed)
	}
	// Bolt is asked for a report every 100 ms. If those stop, an old
	// press is no longer evidence that the key is still down. Ordinary
	// boot keyboards can stay silent for the entire duration of a hold.
	if d.Bolt() && now-b.lastIRQ >= 250 {
		b.keys.repeat = 0
	}
	b.keys.Repeat(now, feed)
}
