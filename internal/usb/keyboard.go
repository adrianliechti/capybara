package usb

// KeyboardStats describes this attachment only. Do not retain raw keystrokes
// in diagnostics.
type KeyboardStats struct {
	Polls, Reports, Short, Errors uint32
	Presses, Probes, ProbeErrors  uint32
	Down                          uint32
	LastSize                      int
	Control                       bool
}

// Match the keyboard report descriptor on Logi Bolt 046d:c548. Product IDs
// alone cannot tell us the layout on a different firmware revision.
const boltDescriptor = "\x05\x01\x09\x06\xa1\x01\x05\x07\x19\xe0\x29\xe7\x15\x00\x25\x01" +
	"\x75\x01\x95\x08\x81\x02\x95\x05\x05\x08\x19\x01\x29\x05\x91\x02" +
	"\x95\x01\x75\x03\x91\x03\x95\x70\x75\x01\x05\x07\x19\x04\x29\x73" +
	"\x81\x02\x95\x05\x19\x87\x29\x8b\x81\x02\x95\x03\x19\x90\x29\x92" +
	"\x81\x02\xc0"

func (d *Device) Bolt() bool {
	return d.Vendor == 0x046d && d.Product == 0xc548 && d.iface == 0
}

// maxReport is the size of the largest descriptor of reports that is read.
const maxReport = 1024

// Each candidate needs at least one interface, HID and endpoint descriptor.
type reportOptions struct {
	items    [maxConfig / (9 + 9 + 7)]reportInterface
	count    int
	pointers [8]reportInterface // that can be mice
	pointing int
}

type reportInterface struct {
	iface byte
	in    Endpoint
	size  uint16
}

func (o *reportOptions) keyboard(d *Device, buf []byte) bool {
	for _, c := range o.items[:o.count] {
		desc := buf[:c.size]
		var keys keyReport
		if d.controlTransfer(0x81, 6, 0x2200, uint16(c.iface), desc) == len(desc) &&
			keys.parse(desc) && keys.size() <= int(c.in.Packet) {
			d.kind, d.iface, d.alt, d.In, d.Out = keyboard, c.iface, 0, c.in, Endpoint{}
			d.keys = keys
			return true
		}
	}
	return false
}

func (d *Device) ReportSize() int {
	if d.keys.count != 0 {
		return d.keys.size()
	}
	if d.bitmap {
		return 16
	}
	return 8
}

func (d *Device) configureKeyboard(buf []byte) bool {
	iface := uint16(d.iface)
	if d.keys.count != 0 {
		d.controlTransfer(0x21, 10, 0, iface, nil) // not all have this
		return true
	}
	if d.Bolt() && d.In.Packet >= 16 {
		desc := buf[:len(boltDescriptor)]
		if d.controlTransfer(0x81, 6, 0x2200, iface, desc) == len(desc) && string(desc) == boltDescriptor {
			// SET_PROTOCOL(Report) explicitly selects the bitmap layout.
			d.bitmap = d.controlTransfer(0x21, 11, 1, iface, nil) == 0
		}
	}
	if !d.bitmap && d.controlTransfer(0x21, 11, 0, iface, nil) != 0 {
		return false
	}
	// Ask Bolt for a periodic report (25 x 4 ms) as a liveness check.
	// Other keyboards report changes only. Repeated states are deduplicated.
	idle := uint16(0)
	if d.Bolt() {
		idle = 25 << 8
	}
	d.controlTransfer(0x21, 10, idle, iface, nil)
	return true
}

func (b *Bus) decodeKeys(now uint32, feed func(byte)) {
	if d := b.Keyboard; d.keys.count != 0 {
		var report [8]byte
		if d.keys.boot(b.report[:d.In.Packet], &report) {
			b.HID.Presses += uint32(b.keys.Report(report[:], now, feed))
		}
	} else if d.bitmap {
		b.HID.Presses += uint32(b.keys.boltReport(b.report[:16], now, feed))
	} else {
		b.HID.Presses += uint32(b.keys.Report(b.report[:8], now, feed))
	}
	b.HID.Down = 0
	for _, key := range b.keys.held[:b.keys.count] {
		if key != 0 {
			b.HID.Down++
		}
	}
}

func (b *Bus) pollKeyboard(now uint32, feed func(byte), brief bool) {
	d, stats := b.Keyboard, &b.HID
	if b.jammed {
		if brief {
			return
		}
		b.jammed = false
		d.clear(&d.In)
	}
	size := d.ReportSize()
	stats.Polls++
	// Always service the interrupt endpoint. Reading GET_REPORT alone
	// can leave the receiver's interrupt queue stuck on the first key.
	n := d.Host.Transfer(d, &d.In, b.report[:d.In.Packet], false)
	if n >= 0 {
		stats.LastSize = n
		if d.keys.id != 0 && n > 0 && b.report[0] != d.keys.id {
			return // the volume or a mouse
		}
		if n >= size && n <= int(d.In.Packet) {
			stats.Reports++
			stats.Control = false
			b.lastIRQ = now
			b.nextProbe = now + 1500
			b.decodeKeys(now, feed)
			return
		}
		stats.Short++
	}
	if n == Failed || n == Stalled {
		b.jammed = true
		stats.Errors++
		b.keys.repeat = 0
	}
	if brief {
		return
	}
	if !stats.Control {
		// Behind a high-speed hub, control transfers to this full-speed
		// receiver can work even if interrupt splits never complete.
		// Probe only a silent Bolt interface.
		if !d.Bolt() || int32(now-b.nextProbe) < 0 {
			return
		}
		// A snapshot only shows keys still down when we ask. Check often
		// enough to catch a short first tap as well as a held key.
		b.nextProbe = now + 20
	}

	// GET_REPORT(Input, ID 0) can supply a missing press, but some
	// receivers return the same snapshot indefinitely. Never repeat it.
	stats.Probes++
	n = d.controlTransfer(0xa1, 1, 0x100, uint16(d.iface), b.report[:size])
	if n != size {
		stats.ProbeErrors++
		stats.Control = false
		b.keys.repeat = 0
		b.nextProbe = now + 5000
		return
	}
	before := stats.Presses
	b.decodeKeys(now, feed)
	b.keys.repeat = 0
	stats.Control = stats.Control || stats.Presses != before
}
