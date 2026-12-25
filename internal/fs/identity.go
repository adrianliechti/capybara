package fs

// UUID is the canonical printable form of a filesystem's UUID. Older
// superblocks have zeroes in these fields. Neither depends on a bus slot.
type UUID [36]byte

func NewUUID(random [16]byte) UUID {
	const hex = "0123456789abcdef"
	random[6] = random[6]&15 | 0x40
	random[8] = random[8]&63 | 0x80
	var id UUID
	j := 0
	for i, b := range random {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			id[j] = '-'
			j++
		}
		id[j], id[j+1] = hex[b>>4], hex[b&15]
		j += 2
	}
	return id
}

func (id UUID) Valid() bool {
	for i, b := range id {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if b != '-' {
				return false
			}
		} else if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	return true
}

const MaxLabel = 32

func ValidLabel(name []byte) bool {
	return len(name) <= MaxLabel && validName(name) && string(name) != "main" && string(name) != "by-uuid"
}

func (v *Volume) Label() []byte {
	n := 0
	for n < len(v.label) && v.label[n] != 0 {
		n++
	}
	return v.label[:n]
}

// The two copies are flushed separately. Until the first write succeeds
// its predecessor or the untouched second copy still identifies the disk.
func (v *Volume) Identify(id UUID, label []byte) Result {
	if !id.Valid() || len(label) != 0 && !ValidLabel(label) {
		return BadName
	}
	if err := v.writable(-1); err != OK {
		return err
	}
	v.begin()
	oldID, oldLabel := v.UUID, v.label
	v.UUID = id
	n := copy(v.label[:], label)
	clear(v.label[n:])
	result := OK
	if !v.writeSuper(v.dev, 0) {
		v.UUID, v.label = oldID, oldLabel
		result = v.broken()
	} else if !v.writeSuper(v.dev, 1) {
		result = v.broken()
	}
	v.end()
	return result
}
