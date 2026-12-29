package wifi

// A Profile holds the network name and the key derived for it. A zero
// profile leaves the station disconnected.
type Profile struct {
	name [MaxName]byte
	size int
	key  Key
	open bool
}

func (p *Profile) Name() []byte { return p.name[:p.size] }

// ParseProfile reads the record written by the local setup program. Both
// fields are hexadecimal, except for the literal "open" in place of a key.
func ParseProfile(line []byte) (Profile, bool) {
	var p Profile
	for i, ch := range line {
		if ch != ' ' {
			continue
		}
		p.size = fromHex(p.name[:], line[:i])
		key := line[i+1:]
		p.open = string(key) == "open"
		if p.size > 0 && (p.open || fromHex(p.key[:], key) == len(p.key)) {
			return p, true
		}
		break
	}
	return Profile{}, false
}

// fromHex returns the size, or zero for invalid input.
func fromHex(to, text []byte) int {
	if len(text)%2 != 0 || len(text) > 2*len(to) {
		return 0
	}
	for i, ch := range text {
		switch {
		case ch >= '0' && ch <= '9':
			ch -= '0'
		case ch >= 'a' && ch <= 'f':
			ch -= 'a' - 10
		default:
			return 0
		}
		to[i/2] = to[i/2]<<4 | ch
	}
	return len(text) / 2
}
