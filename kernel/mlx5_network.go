//go:build baremetal && pcmlx5 && !mlx5check && !mlx5info

package main

import "github.com/adrianliechti/capybara/internal/netstack"

const connectXCheck = false
const connectXInfo = false

func (n *connectXNIC) run() string {
	if why := attach(n, netstack.MAC(n.MAC)); why != "" {
		return why
	}
	if n.Checksums {
		lan.TCPOutput = n
	}
	nicPolled = true
	findAddresses()
	waitForAddress(4)
	return ""
}

func (n *connectXNIC) SendTCP(header, first, second []byte) bool {
	if link != n || wifiCarries() || !n.Device.SendTCP(header, first, second) {
		return false
	}
	n.notify()
	return true
}

func (n *connectXNIC) Send(frame []byte) bool {
	if !n.Device.Send(frame) {
		return false
	}
	n.notify()
	return true
}

func (n *connectXNIC) notify() {
	if !batchSends || n.Pending() >= nicBurst {
		n.Flush()
	}
}

func (n *connectXNIC) flush()     { n.Flush() }
func (*connectXNIC) acknowledge() {} // polled

func (n *connectXNIC) receive() bool {
	n.Poll()
	seen := false
	for range 256 {
		frame := n.Receive()
		if frame == nil {
			break
		}
		if !seen {
			lan.BeginInput()
			seen = true
		}
		lan.InputChecked(frame, n.CheckedTCP())
		n.Return()
	}
	if seen {
		lan.EndInput()
	}
	return seen
}

func (n *connectXNIC) filter() {
	var guests [netstack.MaxHosts - 1][6]byte
	count := 0
	for i := 1; i < netstack.MaxHosts; i++ {
		if h := lan.Host(i); h != nil {
			guests[count] = h.MAC
			count++
		}
	}
	if why := n.SetGuests(guests[:count]); why != "" {
		printText(why)
		put('\n')
		logConnectX()
	}
}

func checkNetworkCPU(uint32) {}
