package usb

// keyReport says where a keyboard without the boot protocol has its keys in a
// report, as its descriptor tells: a bit for each modifier, and a byte for each
// key that is down. Offsets are in bytes.
type keyReport struct {
	id         byte // the first byte of the report, or zero if there is none
	mods, keys byte
	count      byte // of keys, zero if this is no keyboard
}

func (r *keyReport) size() int { return int(max(r.keys+r.count, r.mods+1)) }

// parse looks for the first report with keys.
func (r *keyReport) parse(b []byte) bool {
	const keyPage = 7
	var page, size, count, low uint32
	var id byte
	var offsets [256]uint32 // in bits, by the report's number
	var modifiers [256]byte // byte offset plus one, or zero if absent
	var stack [4][4]uint32
	depth := 0
	*r = keyReport{}
	for len(b) != 0 {
		tag := b[0]
		if tag == 0xfe { // a long item
			if len(b) < 2 || len(b) < 3+int(b[1]) {
				return false
			}
			b = b[3+int(b[1]):]
			continue
		}
		n := int(tag & 3)
		if n == 3 {
			n = 4
		}
		if len(b) < 1+n {
			return false
		}
		value := uint32(0)
		for i, v := range b[1 : 1+n] {
			value |= uint32(v) << (8 * uint(i))
		}
		b = b[1+n:]
		switch tag &^ 3 {
		case 0x04:
			page = value
		case 0x74:
			size = value
		case 0x94:
			count = value
		case 0x84:
			if value == 0 || value >= uint32(len(offsets)) {
				return false
			}
			if id = byte(value); offsets[id] == 0 {
				offsets[id] = 8
			}
		case 0xa4:
			if depth == len(stack) {
				return false
			}
			stack[depth] = [4]uint32{page, size, count, uint32(id)}
			depth++
		case 0xb4:
			if depth == 0 {
				return false
			}
			depth--
			page, size, count, id = stack[depth][0], stack[depth][1], stack[depth][2], byte(stack[depth][3])
		case 0x18:
			low = value
		case 0x80: // input
			at := offsets[id]
			if size > 64 || count > 512 || at > 512 {
				return false
			}
			offsets[id] = at + size*count
			if page == keyPage && value&1 == 0 && at&7 == 0 && offsets[id] <= 512 {
				switch {
				case value&2 != 0 && low == 0xe0 && size == 1 && count == 8:
					modifiers[id] = byte(at/8) + 1
				case value&2 == 0 && size == 8 && count != 0 && modifiers[id] != 0:
					*r = keyReport{id, modifiers[id] - 1, byte(at / 8), byte(min(count, 6))}
					return true
				}
			}
			low = 0
		case 0x90, 0xb0, 0xa0, 0xc0: // these end the local items too
			low = 0
		}
	}
	return false
}

// boot makes a report of the boot protocol, or returns false if this is another
// one, such as that of the volume keys.
func (r *keyReport) boot(b []byte, to *[8]byte) bool {
	if len(b) < r.size() || r.id != 0 && b[0] != r.id {
		return false
	}
	*to = [8]byte{0: b[r.mods]}
	copy(to[2:], b[r.keys:r.keys+r.count])
	return true
}
