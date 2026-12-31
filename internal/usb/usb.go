// Package usb implements a small polled USB host. Memory is fixed at boot. The
// controller owns DMA buffers and copies completed input before returning.
package usb

type Speed byte

const (
	Disconnected Speed = iota
	Full
	Low
	High
	Super // of USB 3, with 5 Gbit/s
)

// States of a link at Super speed that only a warm reset ends.
const (
	LinkInactive   = 6
	LinkCompliance = 10
)

const (
	Again     = -1 // no input available yet
	Failed    = -2
	Stalled   = -3 // the device refuses, until Device.clear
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
	Burst                   byte // packets in a row at Super speed, less one
	Channel                 byte // assigned by a controller with dedicated channels
}

// A controller assigns an address (or xHCI slot), configures the selected
// endpoints and transfers one request at a time per endpoint, of up to 64 KiB.
//
// Transfer returns Again promptly while the device is not done, or after half
// a second if it is to wait. The next call goes on with the same request.
// Restart ends a request that nobody wants to wait for any more. It makes the
// controller's side of an endpoint as good as new, also after an error.
//
// Control, Transfer and Restart may run on several CPUs at once.
type Controller interface {
	Delay(ms uint32)
	Connected(port byte) (present, changed bool)
	Reset(port byte) Speed
	Release(*Device)
	Address(*Device) bool
	Control(*Device, Request, []byte) int
	Configure(*Device) bool
	Transfer(d *Device, ep *Endpoint, data []byte, wait bool) int
	Restart(*Device, *Endpoint) bool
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
	wireless                                     bool
	bitmap                                       bool
	keys                                         keyReport // without the boot protocol
	points                                       pointReport
	nextPoll                                     uint32
	pressed                                      byte // buttons of a mouse
	stuck                                        bool // its endpoint has stopped
	Gone                                         bool // not connected any more
	held                                         bool // by a Disk or Radio, which has to let go first
}

// Device returns one of those that are connected, or nil after the last.
func (b *Bus) Device(n int) *Device {
	for i := range b.devices {
		if b.devices[i].Host != nil && !b.devices[i].Gone {
			if n == 0 {
				return &b.devices[i]
			}
			n--
		}
	}
	return nil
}

// Kind says what a device is used for.
func (d *Device) Kind() string {
	switch d.kind {
	case hub:
		return "hub"
	case keyboard:
		return "keyboard"
	case pointer:
		if d.points.absolute {
			return "tablet"
		}
		return "mouse"
	case ecm:
		return "network"
	case storage:
		return "disk"
	case radio:
		return "Wi-Fi"
	}
	if d.Vendor == 0 {
		return "does not answer"
	}
	return "not used"
}

// Route identifies the controller and ports through the hubs to a
// device. It is useful for locating hardware but not a disk identity.
func (b *Bus) Route(d *Device, ports []byte) (int, []byte) {
	if d != nil {
		for i := range b.roots {
			if b.roots[i].host == d.Host {
				n := len(ports)
				for ; d != nil && n > 0; d = d.Parent {
					n--
					ports[n] = d.Port
				}
				return i + 1, ports[n:]
			}
		}
	}
	return 0, nil
}

// Translator locates the upstream high-speed hub responsible for a
// full/low-speed device, including one behind another full-speed hub.
func (d *Device) Translator() (*Device, byte) {
	if d.Speed < High {
		for d.Parent != nil {
			if d.Parent.Speed == High {
				return d.Parent, d.Port
			}
			d = d.Parent
		}
	}
	return nil, 0
}

// function is what a device does with one of its interfaces.
type function struct {
	kind, iface, alt byte
	in, out          Endpoint
}

type rootHub struct {
	host  Controller
	ports byte
}

// MaxPorts is how many of a controller's ports are in use.
const MaxPorts = 64

const maxConfig = 1024

type Bus struct {
	MatchRadio         func(vendor, product uint16) bool // optional Wi-Fi driver
	roots              [8]rootHub
	nextScan           uint32
	devices            [32]Device
	Count, Errors      int
	Keyboard, Ethernet *Device
	HID                KeyboardStats
	keys               Keyboard
	PS2                PS2
	report             [64]byte
	points             [64]byte
	Released           bool // a mouse is gone, maybe with a button pressed
	next, nextProbe    uint32
	jammed             bool // the keyboard's endpoint has stopped
	lastIRQ            uint32
	scratch            [maxConfig]byte
}

const (
	hub = iota + 1
	keyboard
	ecm
	storage
	radio   // for Wi-Fi
	reports // of input, perhaps from a keyboard
	pointer
)

func word(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }

func (d *Device) controlTransfer(typ, code byte, value, index uint16, data []byte) int {
	return d.Host.Control(d, Request{typ, code, value, index}, data)
}

func (d *Device) get(kind, index byte, buf []byte) bool {
	return d.controlTransfer(0x80, 6, uint16(kind)<<8|uint16(index), 0, buf) == len(buf)
}

// clear makes an endpoint work again after an error, on both sides.
func (d *Device) clear(ep *Endpoint) bool {
	return d.Host.Restart(d, ep) && d.controlTransfer(2, 1, 0, uint16(ep.Address), nil) == 0
}

// Scan enumerates the root ports and remembers them for hotplug.
func (b *Bus) Scan(h Controller, ports byte) {
	if ports == 0 || ports > MaxPorts {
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

// attach returns false if the device does not work after a reset. The last try
// leaves it in the list, so that it rests until its port changes.
func (b *Bus) attach(h Controller, parent *Device, port byte, speed Speed, last bool) bool {
	for i := range b.devices {
		d := &b.devices[i]
		if d.Host != nil {
			continue
		}
		b.Count++
		*d = Device{Host: h, Parent: parent, Port: port, Address: byte(i + 1), Speed: speed, Packet: 8}
		if speed == High {
			d.Packet = 64
		} else if speed == Super {
			d.Packet = 512
		}
		if b.enumerate(d) {
			return true
		}
		d.Ports, d.kind = 0, 0
		if !last {
			b.release(d)
			return false
		}
		break
	}
	b.Errors++
	return true
}

func (b *Bus) enumerate(d *Device) bool {
	buf := b.scratch[:]
	if !d.Host.Address(d) || !d.get(1, 0, buf[:8]) || buf[0] < 18 || buf[1] != 1 {
		return false
	}
	if d.Speed == High && buf[7] != 64 || d.Speed == Low && buf[7] != 8 {
		return false
	}
	switch {
	case d.Speed == Super:
		if buf[7] != 9 { // the power of two
			return false
		}
	case buf[7] == 8 || buf[7] == 16 || buf[7] == 32 || buf[7] == 64:
		d.Packet = uint16(buf[7])
	default:
		return false
	}
	if !d.get(1, 0, buf[:18]) {
		return false
	}
	d.Vendor, d.Product = word(buf[8:]), word(buf[10:])
	d.wireless = b.MatchRadio != nil && b.MatchRadio(d.Vendor, d.Product)
	// A network device may advertise RNDIS first and CDC-ECM second.
	var hid reportOptions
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
		chosen := d.selectConfig(buf[:n], &hid)
		hid.findPointers(buf[:n])
		if chosen || hid.pointing != 0 {
			break
		}
		hid.count = 0
	}
	if hid.count == 0 && hid.pointing == 0 && (d.kind == 0 || d.kind == storage && d.Out.Packet == 0) {
		return true
	}
	if d.controlTransfer(0, 9, uint16(d.config), 0, nil) != 0 {
		return false
	}
	d.Host.Delay(5)
	if d.kind == 0 || d.kind == storage {
		// Only a report descriptor can distinguish a keyboard from a
		// mouse or another HID. Keep the disk if none have keys.
		if !hid.keyboard(d, buf) && d.Out.Packet == 0 && d.kind == storage {
			return true
		}
	}
	if d.kind == 0 || d.kind == keyboard {
		hid.pointer(d, buf)
	}
	if d.kind == 0 {
		return true
	}
	if d.alt != 0 && d.controlTransfer(1, 11, uint16(d.alt), uint16(d.iface), nil) != 0 {
		return false
	}
	if d.kind == hub {
		kind := byte(0x29)
		if d.Speed == Super {
			// It finds its part of a route by the number of hubs above.
			kind = 0x2a
			depth := uint16(0)
			for p := d.Parent; p != nil; p = p.Parent {
				depth++
			}
			if d.controlTransfer(0x20, 12, depth, 0, nil) != 0 {
				return false
			}
		}
		if d.controlTransfer(0xa0, 6, uint16(kind)<<8, 0, buf[:7]) != 7 || buf[1] != kind || buf[2] == 0 {
			return false
		}
		d.Ports = min(buf[2], byte(15))
		if d.Speed == High {
			d.Think = byte(word(buf[3:])>>5) & 3
		}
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
	case ecm:
		if b.Ethernet == nil {
			b.Ethernet = d
		}
	}
	return true
}

// selectConfig walks descriptor boundaries, keeping endpoints on the same
// interface and alternate setting. A keyboard goes before a disk in the same
// device, and one with the boot protocol before one without.
func (d *Device) selectConfig(buf []byte, hid *reportOptions) bool {
	if len(buf) < 9 || buf[0] != 9 || buf[1] != 2 || int(word(buf[2:])) != len(buf) || buf[5] == 0 {
		return false
	}
	d.config = buf[5]
	var kind, iface, alt byte
	var in, out Endpoint
	cdc, uas := false, false
	var disk function
	var size uint16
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
			kind, iface, alt, size = 0, desc[2], desc[3], 0
			in, out = Endpoint{}, Endpoint{}
			switch {
			case desc[5] == 9 && alt == 0:
				d.kind, d.iface = hub, iface
				return true
			case desc[5] == 3 && desc[6] == 1 && desc[7] == 1 && alt == 0:
				kind = keyboard
			case desc[5] == 3 && desc[7] <= 1 && alt == 0:
				kind = reports
			case desc[5] == 2 && desc[6] == 6:
				cdc = true
				d.control = iface
			case desc[5] == 10 && cdc:
				kind = ecm
			case desc[5] == 8 && desc[6] == 6 && desc[7] == 0x50:
				kind = storage
			case desc[5] == 0xff && d.wireless:
				kind = radio
			case desc[5] == 8 && desc[7] == 0x62:
				uas = true
			}
		case 0x21: // HID
			if kind == reports && n >= 9 && desc[6] == 0x22 {
				size = word(desc[7:])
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
			if ep.Address&0x70 != 0 || ep.Address&15 == 0 || ep.Packet == 0 || ep.Packet > 1024 {
				continue
			}
			if d.Speed == Super && len(buf)-i >= 6 && buf[i+1] == 0x30 {
				ep.Burst = min(buf[i+2], 15) // from the companion that follows
			}
			if kind == keyboard {
				if ep.Type == Interrupt && ep.Address&128 != 0 && ep.Packet >= 8 && ep.Packet <= 64 {
					d.kind, d.iface, d.In = kind, iface, ep
					return true
				}
			} else if kind == reports {
				if ep.Type == Interrupt && ep.Address&128 != 0 && ep.Packet <= 64 &&
					size != 0 && size <= maxReport && hid.count < len(hid.items) {
					hid.items[hid.count] = reportInterface{iface, ep, size}
					hid.count++
					kind = 0 // one input endpoint per interface
				}
			} else if ep.Type == Bulk && validBulk(d.Speed, ep.Packet) {
				if ep.Address&128 != 0 {
					in = ep
				} else if out.Packet == 0 {
					out = ep
				}
				if in.Packet == 0 || out.Packet == 0 {
					continue
				}
				if kind != storage {
					d.kind, d.iface, d.alt, d.In, d.Out = kind, iface, alt, in, out
					return true
				}
				if disk.kind == 0 {
					disk = function{kind, iface, alt, in, out}
				}
			}
		}
	}
	if disk.kind == 0 && uas {
		disk.kind = storage // without endpoints, see Disk.Start
	}
	d.kind, d.iface, d.alt, d.In, d.Out = disk.kind, disk.iface, disk.alt, disk.in, disk.out
	return disk.kind != 0 || hid.count != 0
}

// Bulk endpoints use a single packet size of 1024 bytes at super speed and 512
// at high speed, and powers of two from 8 to 64 at full speed. Low speed has no
// bulk pipes.
func validBulk(speed Speed, packet uint16) bool {
	return speed == Super && packet == 1024 || speed == High && packet == 512 ||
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

// connected asks for the state of a port. Root ports use controller registers.
// A downstream port uses hub class transfers, for which the buffer has four
// bytes. The answer is not ok if the hub does not give one.
func connected(h Controller, parent *Device, port byte, buf []byte) (present, changed, ok bool) {
	if parent == nil {
		present, changed = h.Connected(port)
		return present, changed, true
	}
	if parent.controlTransfer(0xa3, 0, 0, uint16(port), buf[:4]) != 4 {
		return false, false, false
	}
	if link := word(buf) >> 5 & 15; parent.Speed == Super && (link == LinkInactive || link == LinkCompliance) {
		parent.controlTransfer(0x23, 3, 28, uint16(port), nil) // BH_PORT_RESET
		return false, false, true
	}
	return buf[0]&1 != 0, buf[2]&1 != 0, true
}

// present asks whether a device and the hubs above it are still there.
func (d *Device) present(buf []byte) bool {
	for ; d != nil; d = d.Parent {
		if d.Gone {
			return false
		}
		if here, changed, ok := connected(d.Host, d.Parent, d.Port, buf); ok && (!here || changed) {
			return false
		}
	}
	return true
}

func (b *Bus) scanPort(h Controller, parent *Device, port byte, hot bool) {
	present, changed, ok := connected(h, parent, port, b.scratch[:4])
	if !ok {
		return // its hub may be gone, which the port of that tells
	}
	for i := range b.devices {
		d := &b.devices[i]
		if d.Host != h || d.Parent != parent || d.Port != port {
			continue
		}
		// An unsupported or failed device stays too, until its port changes.
		if present && !changed && !d.Gone || b.fixed(d) || !b.drop(d) {
			return
		}
		break
	}
	if !present {
		return
	}
	if hot {
		h.Delay(100) // connection debounce
	}
	for try := 1; ; try++ {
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
		if b.attach(h, parent, port, speed, try == 3) {
			return
		}
	}
}

// fixed is true for the network adapter and the hubs above it. They are never
// reset, which preserves active DMA and the current DHCP lease.
func (b *Bus) fixed(d *Device) bool {
	for e := b.Ethernet; e != nil; e = e.Parent {
		if e == d {
			return true
		}
	}
	return false
}

// drop lets go of a device that is gone, and of all behind it. It returns false
// as long as somebody still uses one of them.
func (b *Bus) drop(d *Device) bool {
	d.Gone = true
	free := !d.held
	for i := range b.devices {
		if c := &b.devices[i]; c.Host != nil && c.Parent == d && !b.drop(c) {
			free = false
		}
	}
	if d == b.Keyboard {
		b.Keyboard = nil
		b.keys.reset()
		b.jammed = false
		b.HID = KeyboardStats{}
	}
	if d.pressed != 0 {
		d.pressed, b.Released = 0, true
	}
	if free {
		b.release(d)
	}
	return free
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
		if d.Speed == Super {
			// The other speeds are behind the hub's twin for USB 2.
			d.controlTransfer(0x23, 1, 29, port, nil) // C_BH_PORT_RESET
			d.controlTransfer(0x23, 1, 25, port, nil) // C_PORT_LINK_STATE
			d.controlTransfer(0x23, 1, 16, port, nil)
			return Super
		}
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

// PollKeys is called from the shell loop. The HID interrupt endpoint can
// return NAK indefinitely when the keyboard is idle.
func (b *Bus) PollKeys(now uint32, feed func(byte)) {
	b.CheckPorts(now)
	b.Keys(now, feed, false)
}

// CheckPorts finds out twice a second what came and went.
func (b *Bus) CheckPorts(now uint32) {
	if int32(now-b.nextScan) < 0 {
		return
	}
	b.nextScan = now + 500
	for _, r := range b.roots {
		for p := byte(1); p <= r.ports; p++ {
			b.scanPort(r.host, nil, p, true)
		}
	}
	for i := range b.devices {
		d := &b.devices[i]
		for p := byte(1); p <= d.Ports; p++ {
			b.scanPort(d.Host, d, p, true)
		}
	}
}

// Keys delivers text through feed and returns a newly pressed function key
// (1 to 12), or zero. With brief it never waits for a device.
func (b *Bus) Keys(now uint32, feed func(byte), brief bool) byte {
	d := b.Keyboard
	if d == nil {
		return 0
	}
	b.keys.function = 0
	if b.HID.Polls == 0 {
		b.next = now
		b.nextProbe = now + 1500
	}
	if int32(now-b.next) >= 0 {
		interval := uint32(d.In.Interval)
		if d.Speed >= High {
			interval = (1 << (min(max(interval, 1), 11) - 1)) / 8
		}
		if b.HID.Control {
			interval = 12
		}
		b.next = now + max(interval, 1)
		b.pollKeyboard(now, feed, brief)
	}
	// Bolt is asked for a report every 100 ms. If those stop, an old
	// press is no longer evidence that the key is still down. Ordinary
	// boot keyboards can stay silent for the entire duration of a hold.
	if d.Bolt() && now-b.lastIRQ >= 250 {
		b.keys.repeat = 0
	}
	b.keys.Repeat(now, feed)
	return b.keys.function
}
