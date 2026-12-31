package usb

// Pointed is one report of a mouse or a tablet.
type Pointed struct {
	Buttons    byte  // a bit for each, the left one first
	Absolute   bool  // X and Y are a place from 0 to 32767, not steps
	X, Y       int32 // to the right and down
	Wheel, Pan int32 // up and to the right
}

const pointedMax = 32767

// field is a number in a report, by bits. It has no size if it is missing.
type field struct {
	at       uint16
	size     byte
	min, max int32
}

func (f *field) read(b []byte) int32 {
	v := uint32(0)
	for i := range int(f.size) {
		at := int(f.at) + i
		v |= uint32(b[at/8]>>(at%8)&1) << i
	}
	if f.min < 0 && f.size < 32 && v>>(f.size-1) != 0 {
		v |= ^uint32(0) << f.size
	}
	return int32(v)
}

// place scales an axis of a tablet.
func (f *field) place(b []byte) int32 {
	v := min(max(f.read(b), f.min), f.max)
	return int32(int64(v-f.min) * pointedMax / int64(f.max-f.min))
}

// pointReport says where a mouse or a tablet has what in its reports, as its
// descriptor tells.
type pointReport struct {
	id               byte // the first byte, or zero if there is none
	count            byte // of buttons
	absolute         bool
	size             int // of the part that matters, in bytes
	buttons          uint16
	x, y, wheel, pan field
}

func (r *pointReport) found() bool { return r.x.size != 0 && r.y.size != 0 }

// parse looks for the first report of a mouse with both axes.
func (r *pointReport) parse(b []byte) bool {
	const desktop, buttonPage, consumer = 1, 9, 12
	var page, size, count uint32
	var low, high int32
	var usages [16]uint32
	var used int
	var first uint32 // of a range of usages
	var id byte
	var offsets [256]uint16
	var stack [4]struct {
		page, size, count uint32
		low, high         int32
		id                byte
	}
	depth, level, mouse := 0, 0, false
	*r = pointReport{}
	for len(b) != 0 {
		tag := b[0]
		if tag == 0xfe { // a long item
			if len(b) < 2 || len(b) < 3+int(b[1]) {
				break
			}
			b = b[3+int(b[1]):]
			continue
		}
		n := int(tag & 3)
		if n == 3 {
			n = 4
		}
		if len(b) < 1+n {
			break
		}
		value := uint32(0)
		for i, v := range b[1 : 1+n] {
			value |= uint32(v) << (8 * uint(i))
		}
		signed := int32(value)
		if n != 0 && n != 4 {
			shift := uint(32 - 8*n)
			signed = int32(value<<shift) >> shift
		}
		b = b[1+n:]
		switch tag &^ 3 {
		case 0x04:
			page = value
		case 0x14:
			low = signed
		case 0x24:
			high = signed
			if low >= 0 && signed < 0 {
				high = int32(value) // it has forgotten the sign
			}
		case 0x74:
			size = value
		case 0x94:
			count = value
		case 0x84:
			if id != byte(value) && r.found() {
				return true
			}
			if id = byte(value); offsets[id] == 0 {
				offsets[id] = 8
			}
		case 0xa4, 0xb4:
			if tag&^3 == 0xb4 {
				depth--
			}
			if depth < 0 || depth == len(stack) {
				return false
			}
			s := &stack[depth]
			if tag&^3 == 0xa4 {
				s.page, s.size, s.count, s.low, s.high, s.id = page, size, count, low, high, id
				depth++
			} else {
				page, size, count, low, high, id = s.page, s.size, s.count, s.low, s.high, s.id
			}
		case 0x08, 0x18:
			if n < 4 {
				value |= page << 16
			}
			if tag&^3 == 0x18 {
				first = value
			} else if used < len(usages) {
				usages[used] = value
				used++
			}
		case 0xa0:
			if level == 0 {
				mouse = used != 0 && (usages[0] == desktop<<16|1 || usages[0] == desktop<<16|2)
			}
			level++
			used, first = 0, 0
		case 0xc0:
			if level--; level == 0 && r.found() {
				return true
			}
			used, first = 0, 0
		case 0x80: // input
			at := offsets[id]
			if size > 32 || count > 512 || uint32(at)+size*count > 512 {
				return false
			}
			offsets[id] = at + uint16(size*count)
			variable := value&3 == 2
			for i := uint32(0); mouse && variable && i < count; i++ {
				usage := first + i
				if used != 0 {
					usage = usages[min(int(i), used-1)]
				}
				f := field{at + uint16(i*size), byte(size), low, high}
				to := (*field)(nil)
				switch usage {
				case desktop<<16 | 0x30:
					to, r.absolute = &r.x, value&4 == 0
				case desktop<<16 | 0x31:
					to = &r.y
				case desktop<<16 | 0x38:
					to = &r.wheel
				case consumer<<16 | 0x238:
					to = &r.pan
				case buttonPage<<16 | 1:
					if size == 1 && r.count == 0 {
						r.buttons, r.count = f.at, byte(min(count-i, 8))
						r.id = id
						r.size = max(r.size, (int(f.at)+int(r.count)+7)/8)
					}
				}
				if to != nil && to.size == 0 && size != 0 && high > low {
					*to, r.id = f, id
					r.size = max(r.size, (int(f.at)+int(size)+7)/8)
				}
			}
			used, first = 0, 0
		case 0x90, 0xb0:
			used, first = 0, 0
		}
	}
	return r.found()
}

func (r *pointReport) read(b []byte) (p Pointed, ok bool) {
	if len(b) < r.size || r.id != 0 && b[0] != r.id {
		return p, false
	}
	for i := range int(r.count) {
		at := int(r.buttons) + i
		p.Buttons |= b[at/8] >> (at % 8) & 1 << i
	}
	if p.Absolute = r.absolute; r.absolute {
		p.X, p.Y = r.x.place(b), r.y.place(b)
	} else {
		p.X, p.Y = r.x.read(b), r.y.read(b)
	}
	if r.wheel.size != 0 {
		p.Wheel = r.wheel.read(b)
	}
	if r.pan.size != 0 {
		p.Pan = r.pan.read(b)
	}
	return p, true
}

// findPointers notes the interfaces for input that are no boot keyboards.
func (o *reportOptions) findPointers(buf []byte) {
	o.pointing = 0
	input, iface, size := false, byte(0), uint16(0)
	for i := 0; i+1 < len(buf); {
		n := int(buf[i])
		if n < 2 || n > len(buf)-i {
			return
		}
		desc := buf[i : i+n]
		i += n
		switch {
		case desc[1] == 4 && n >= 9:
			input = desc[5] == 3 && desc[3] == 0 && !(desc[6] == 1 && desc[7] == 1)
			iface, size = desc[2], 0
		case desc[1] == 0x21 && n >= 9 && desc[6] == 0x22:
			size = word(desc[7:])
		case desc[1] == 5 && n >= 7 && input && desc[2]&0x80 != 0 && desc[3]&3 == Interrupt:
			ep := Endpoint{Address: desc[2], Type: Interrupt, Packet: word(desc[4:]) & 0x7ff, Interval: desc[6]}
			if ep.Address&15 != 0 && ep.Packet != 0 && ep.Packet <= 64 && size != 0 && size <= maxReport && o.pointing < len(o.pointers) {
				o.pointers[o.pointing] = reportInterface{iface, ep, size}
				o.pointing++
				input = false
			}
		}
	}
}

// pointer finds a mouse or a tablet, maybe beside a keyboard. Its endpoint
// takes the place of one for output, which neither of them has.
func (o *reportOptions) pointer(d *Device, buf []byte) {
	for _, c := range o.pointers[:o.pointing] {
		desc := buf[:c.size]
		if d.kind == keyboard && c.iface == d.iface ||
			d.controlTransfer(0x81, 6, 0x2200, uint16(c.iface), desc) != len(desc) {
			continue
		}
		if !d.points.parse(desc) || d.points.size > int(c.in.Packet) {
			d.points = pointReport{}
			continue
		}
		d.controlTransfer(0x21, 11, 1, uint16(c.iface), nil) // the reports of the descriptor
		d.controlTransfer(0x21, 10, 0, uint16(c.iface), nil) // and only when something happens
		d.Out = c.in
		if d.kind == 0 {
			d.kind = pointer
		}
		return
	}
}

// Pointers passes on what mice and tablets report. With brief it never waits
// for a device.
func (b *Bus) Pointers(now uint32, feed func(Pointed), brief bool) {
	for i := range b.devices {
		d := &b.devices[i]
		if d.Host == nil || d.Gone || !d.points.found() || int32(now-d.nextPoll) < 0 {
			continue
		}
		interval := uint32(d.Out.Interval)
		if d.Speed >= High {
			interval = (1 << (min(max(interval, 1), 11) - 1)) / 8
		}
		d.nextPoll = now + min(max(interval, 1), 8)
		if d.stuck {
			if brief {
				continue
			}
			d.stuck = !d.clear(&d.Out)
		}
		// Several reports can wait after a pause.
		for range 4 {
			n := d.Host.Transfer(d, &d.Out, b.points[:d.Out.Packet], false)
			if n == Failed || n == Stalled {
				d.stuck = true
			}
			if n <= 0 {
				break
			}
			if p, ok := d.points.read(b.points[:min(n, len(b.points))]); ok {
				d.pressed = p.Buttons
				feed(p)
			}
		}
	}
}
