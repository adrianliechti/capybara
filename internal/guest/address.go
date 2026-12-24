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
