package usb

// PS2 is a keyboard at a PC's own connector, or the one of a virtual machine,
// also if that is VirtIO's, see Key.
// Its keys mean the same as those of a USB keyboard. It sends the codes of the
// first PC (set 1), to which the controller translates others.
type PS2 struct {
	Found   bool // set by the driver
	Presses uint32

	keys  Keyboard
	down  [6]byte // like the report of a USB keyboard
	mods  byte
	extra bool // the code belongs to the keys that the first PC did not have
	skip  int  // codes of the Pause key
}

// The usages of the keys, by their code. Those that change others are apart.
const (
	ps2Keys = "\x00\x29\x1e\x1f\x20\x21\x22\x23\x24\x25\x26\x27\x2d\x2e\x2a\x2b" +
		"\x14\x1a\x08\x15\x17\x1c\x18\x0c\x12\x13\x2f\x30\x28\x00\x04\x16" +
		"\x07\x09\x0a\x0b\x0d\x0e\x0f\x33\x34\x35\x00\x31\x1d\x1b\x06\x19" +
		"\x05\x11\x10\x36\x37\x38\x00\x55\x00\x2c\x39\x3a\x3b\x3c\x3d\x3e" +
		"\x3f\x40\x41\x42\x43\x53\x47\x5f\x60\x61\x56\x5c\x5d\x5e\x57\x59" +
		"\x5a\x5b\x62\x63\x00\x00\x64\x44\x45"
	ps2Extra = "\x1c\x58\x35\x54\x47\x4a\x48\x52\x49\x4b\x4b\x50\x4d\x4f\x4f\x4d\x50\x51\x51\x4e\x52\x49\x53\x4c"
)

// Code takes the next byte. Like Keys, it returns a newly pressed function key.
func (p *PS2) Code(code byte, now uint32, feed func(byte)) byte {
	p.keys.function = 0
	p.decode(code, now, feed)
	return p.keys.function
}

func (p *PS2) decode(code byte, now uint32, feed func(byte)) {
	switch {
	case p.skip != 0:
		p.skip--
		return
	case code == 0xe1:
		p.skip = 2
		return
	case code == 0xe0:
		p.extra = true
		return
	}
	extra, up := p.extra, code&0x80 != 0
	p.extra = false
	code &= 0x7f
	key := byte(0)
	switch {
	case code == 0x1d && extra:
		key = 0xe4
	case code == 0x1d:
		key = 0xe0
	case code == 0x38 && extra:
		key = 0xe6
	case code == 0x38:
		key = 0xe2
	case extra && code == 0x5b:
		key = 0xe3
	case extra && code == 0x5c:
		key = 0xe7
	case extra: // also has shifts that nobody presses, which count for nothing
		for i := 0; i < len(ps2Extra); i += 2 {
			if ps2Extra[i] == code {
				key = ps2Extra[i+1]
			}
		}
	case code == 0x2a:
		key = 0xe1
	case code == 0x36:
		key = 0xe5
	case int(code) < len(ps2Keys):
		key = ps2Keys[code]
	}
	p.change(key, up, now, feed)
}

// Key takes a key by its usage. Like Keys, it returns a newly pressed function
// key.
func (p *PS2) Key(usage byte, down bool, now uint32, feed func(byte)) byte {
	p.keys.function = 0
	p.change(usage, !down, now, feed)
	return p.keys.function
}

func (p *PS2) change(key byte, up bool, now uint32, feed func(byte)) {
	switch {
	case key == 0:
		return
	case key >= 0xe0 && up:
		p.mods &^= 1 << (key & 7)
	case key >= 0xe0:
		p.mods |= 1 << (key & 7)
	default:
		free := -1
		for i, k := range p.down {
			if k == key {
				if !up {
					return // the keyboard repeats it, and so does Repeat
				}
				p.down[i] = 0
			} else if k == 0 {
				free = i
			}
		}
		if !up {
			if free < 0 {
				return
			}
			p.down[free] = key
		}
	}
	p.Presses += uint32(p.keys.update(p.mods, p.down[:], now, feed))
}

func (p *PS2) Repeat(now uint32, feed func(byte)) { p.keys.Repeat(now, feed) }
