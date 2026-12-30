package shell

import "github.com/adrianliechti/capybara/internal/fs"

// Both /bin/system and the kernel parse the same command. There is no
// implicit client rule, even when exporting the entire host.
type NFSCommand struct {
	Action, Name, Dir, Client []byte
	Network, Mask             uint32
}

func ParseNFS(args []byte) (NFSCommand, bool) {
	var c NFSCommand
	c.Action, args = word(args)
	switch string(c.Action) {
	case "", "on", "off":
		return c, len(trim(args)) == 0
	case "add", "remove":
	default:
		return c, false
	}
	c.Name, args = word(args)
	root := string(c.Name) == "/"
	if !root && !fs.ValidLabel(c.Name) {
		return c, false
	}
	if string(c.Action) == "remove" {
		return c, len(trim(args)) == 0
	}
	var ok bool
	c.Dir, args, ok = pathWord(args)
	if !ok || len(c.Dir) == 0 {
		return c, false
	}
	if root && len(trim(args)) == 0 {
		// "add / CLIENT" is shorthand for "add / / CLIENT".
		c.Client, c.Dir = c.Dir, c.Name
	} else {
		c.Client, args, ok = pathWord(args)
		if !ok || len(trim(args)) != 0 {
			return c, false
		}
	}
	if root != (string(c.Dir) == "/") || c.Dir[0] != '/' {
		return c, false
	}
	var buf [fs.HostPath]byte
	if string(Resolve(nil, c.Dir, buf[:])) != string(c.Dir) {
		return c, false
	}
	if string(c.Client) == "*" {
		return c, true
	}
	// Parse exactly four decimal octets. Reject ambiguous leading zeroes
	// and CIDRs with host bits set instead of silently widening a grant.
	b := c.Client
	for i := 0; i < 4; i++ {
		n, rest, valid := decimalByte(b)
		if !valid {
			return c, false
		}
		c.Network = c.Network<<8 | n
		b = rest
		if i < 3 {
			if len(b) == 0 || b[0] != '.' {
				return c, false
			}
			b = b[1:]
		}
	}
	c.Mask = ^uint32(0)
	if len(b) != 0 {
		width, rest, valid := decimalByte(b[1:])
		if b[0] != '/' || !valid || len(rest) != 0 || width > 32 {
			return c, false
		}
		c.Mask <<= 32 - width
	}
	return c, c.Network&^c.Mask == 0 && (c.Mask != ^uint32(0) || c.Network != 0 && c.Network != ^uint32(0))
}

func decimalByte(b []byte) (uint32, []byte, bool) {
	var value uint32
	i := 0
	for i < len(b) && b[i] >= '0' && b[i] <= '9' {
		value = value*10 + uint32(b[i]-'0')
		if value > 255 || i > 0 && b[0] == '0' {
			return 0, nil, false
		}
		i++
	}
	return value, b[i:], i != 0
}
