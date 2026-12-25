package guest

import "github.com/adrianliechti/capybara/internal/netstack"

// Network says whether a guest has an address of its own, rather than ports
// of Capybara's. The router gives it one, unless Address has a fixed one.
type Network struct {
	Own                    bool
	Address, Mask, Gateway netstack.IP
}

// parse reads IP/BITS,GATEWAY. The gateway may be missing.
func (n *Network) parse(b []byte) bool {
	slash, comma := 0, 0
	for slash < len(b) && b[slash] != '/' {
		slash++
	}
	for comma = slash; comma < len(b) && b[comma] != ','; {
		comma++
	}
	if slash == len(b) {
		return false
	}
	*n = Network{Own: true, Address: netstack.ParseIP(b[:slash])}
	bits, ok := number(b[slash+1:comma], 1, 30)
	if !ok || n.Address == 0 {
		return false
	}
	n.Mask = ^netstack.IP(0) << (32 - uint(bits))
	if host := n.Address &^ n.Mask; host == 0 || host == ^n.Mask {
		return false // the network itself, or its broadcast address
	}
	if comma == len(b) {
		return true
	}
	n.Gateway = netstack.ParseIP(b[comma+1:])
	return n.Gateway != 0 && n.Gateway != n.Address && n.Gateway&n.Mask == n.Address&n.Mask
}

// Forward publishes a port on an IPv4 address of the host. The defaults
// are TCP and all local addresses.
type Forward struct {
	Host, Guest uint16
	IP          netstack.IP
	UDP         bool
	Service     byte // one-based index in a Compose plan, zero outside one
}

func (f Forward) Conflicts(g Forward) bool {
	return f.Host == g.Host && f.UDP == g.UDP && (f.IP == 0 || g.IP == 0 || f.IP == g.IP)
}

// Publish parses [IP:]HOST:GUEST[/tcp|udp] for both settings and commands.
func (c *Config) Publish(value []byte) string {
	const usage = "forward must be [IP:]HOST:GUEST[/tcp|udp]"
	if c.ForwardCount == MaxForwards {
		return "too many forwards"
	}
	ports, proto := cut(value, '/')
	f := Forward{UDP: string(proto) == "udp"}
	if proto != nil && !f.UDP && string(proto) != "tcp" {
		return usage
	}
	host, rest := cut(ports, ':')
	guest, last := cut(rest, ':')
	if last != nil {
		switch string(host) {
		case "127.0.0.1":
			f.IP = netstack.Loopback
		case "0.0.0.0":
		default:
			if f.IP = netstack.ParseIP(host); f.IP == 0 {
				return usage
			}
		}
		host, guest = guest, last
	}
	from, ok1 := number(host, 1, 65535)
	to, ok2 := number(guest, 1, 65535)
	if !ok1 || !ok2 {
		return usage
	}
	f.Host, f.Guest = uint16(from), uint16(to)
	for _, prev := range c.Forwards[:c.ForwardCount] {
		if f.Conflicts(prev) {
			return "host port is there twice"
		}
	}
	c.Forwards[c.ForwardCount] = f
	c.ForwardCount++
	return ""
}
