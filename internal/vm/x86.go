package vm

// X86Move describes a single scalar MMIO access. Nested paging supplies
// the guest physical address, so only the operand, width and instruction
// length must be decoded. Never approximate a string or read-modify-write
// operation as a single load or store.
type X86Move struct {
	Length, Width, Dest, Register uint8
	Write, High, Sign, Immediate  bool
	Value                         uint64
}

// DecodeX86Move accepts 16-, 32- and 64-bit code segments. Bytes may end
// early when the next instruction page is absent.
func DecodeX86Move(code []byte, mode int) (X86Move, bool) {
	var m X86Move
	if mode != 16 && mode != 32 && mode != 64 {
		return m, false
	}
	var rex byte
	i, addr, size := 0, mode/8, min(mode/8, 4)
	var operand, address bool
prefix:
	for i < len(code) && i < 15 {
		switch b := code[i]; b {
		case 0x26, 0x2e, 0x36, 0x3e, 0x64, 0x65: // segment
		case 0x66:
			operand = true
		case 0x67:
			address = true
		default:
			if mode != 64 || b&0xf0 != 0x40 {
				break prefix
			}
			rex = b
			i++
			continue
		}
		rex = 0
		i++
	}
	if i >= len(code) || i >= 15 {
		return m, false
	}
	if operand {
		size = 6 - size
	}
	if rex&8 != 0 {
		size = 8
	}
	if address {
		addr = 6 - min(addr, 4)
		if mode == 64 {
			addr = 4
		}
	}
	op := code[i]
	i++
	m.Width, m.Dest = uint8(size), uint8(size)
	switch op {
	case 0x88, 0x89, 0x8a, 0x8b, 0xa0, 0xa1, 0xa2, 0xa3, 0xc6, 0xc7:
		m.Immediate = op >= 0xc6
		m.Write = m.Immediate || op == 0x88 || op == 0x89 || op == 0xa2 || op == 0xa3
		if op&1 == 0 {
			m.Width, m.Dest = 1, 1
		}
	case 0x0f:
		if i >= len(code) {
			return m, false
		}
		ext := code[i]
		i++
		if ext&0xf6 != 0xb6 { // MOVZX/MOVSX
			return m, false
		}
		m.Width, m.Sign = 1+ext&1, ext&8 != 0
	case 0x63: // MOVSXD
		if mode != 64 || size != 8 {
			return m, false
		}
		m.Width, m.Sign = 4, true
	default:
		return m, false
	}
	if op >= 0xa0 && op <= 0xa3 { // moffs
		i += addr
	} else {
		if i >= len(code) || code[i] >= 0xc0 {
			return m, false
		}
		mod, rm := code[i]>>6, code[i]&7
		m.Register = code[i]>>3&7 | (rex&4)<<1
		if m.Dest == 1 && rex == 0 && m.Register >= 4 {
			m.High = true
			m.Register -= 4
		}
		i++
		if addr != 2 && rm == 4 { // SIB
			if i >= len(code) {
				return m, false
			}
			rm = code[i] & 7
			i++
		}
		switch mod {
		case 0:
			if addr == 2 && rm == 6 || addr != 2 && rm == 5 {
				i += min(addr, 4)
			}
		case 1:
			i++
		case 2:
			i += min(addr, 4)
		}
	}
	if m.Immediate {
		n := min(int(m.Width), 4)
		if m.Register != 0 || m.High || i+n > len(code) {
			return m, false
		}
		for j := 0; j < n; j++ {
			m.Value |= uint64(code[i+j]) << (8 * j)
		}
		if m.Width == 8 {
			m.Value = uint64(int64(int32(m.Value)))
		}
		i += n
	}
	m.Length = uint8(i)
	return m, i <= 15 && i <= len(code)
}

// Store extracts the low bytes sent to a device on a MOV store.
func (m X86Move) Store(reg uint64) uint64 {
	if m.Immediate {
		return m.Value
	}
	if m.High {
		reg >>= 8
	}
	return reg & (^uint64(0) >> (64 - 8*m.Width))
}

// Load merges a device read into the saved destination. Writes to 32-bit
// registers zero their upper halves, even after a sign-extending load.
func (m X86Move) Load(old, data uint64) uint64 {
	shift := 64 - 8*m.Width
	data <<= shift
	if m.Sign {
		data = uint64(int64(data) >> shift)
	} else {
		data >>= shift
	}
	if m.High {
		return old&^0xff00 | data<<8
	}
	switch m.Dest {
	case 1:
		return old&^255 | data
	case 2:
		return old&^65535 | uint64(uint16(data))
	case 4:
		return uint64(uint32(data))
	}
	return data
}
