//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/usb"
)

type ethernet interface {
	netstack.Link
	LinkUp() bool
	Receive() []byte
}

var usbNIC usb.Ethernet
var nic struct {
	ethernet
	mac       [6]byte
	carrier   bool
	nextCheck uint64
}
var network netstack.Stack
var sockets [netstack.MaxSockets]netstack.Socket

// GET_BOARD_MAC_ADDRESS returns six bytes in network order.
func boardMAC() [6]byte {
	req := [...]uint32{0, 0, 0x10003, 8, 0, 0, 0, 0}
	if !property(req[:]) || req[4]&0x7fffffff < 6 {
		return [6]byte{}
	}
	lo, hi := req[5], req[6]
	return [6]byte{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
}

func initNetwork() {
	if nic.ethernet == nil && devices.Ethernet != nil && usbNIC.Init(devices.Ethernet) {
		nic.ethernet, nic.mac = &usbNIC, usbNIC.MAC
	}
	if nic.ethernet == nil {
		text("Ethernet unavailable\n")
		return
	}
	serviceNetwork()
	// A connected link will often answer immediately. Continue in the
	// background if negotiation is still in progress.
	if nic.carrier {
		waitNetwork(350)
	}
	printAddress()
}

func serviceNetwork() {
	if nic.ethernet == nil {
		return
	}
	network.Attach(sockets[:])
	now := millis()
	if now >= nic.nextCheck {
		nic.nextCheck = now + 500
		// A cable change can move us to another LAN. Discard the old
		// address on link loss and start discovery immediately on return.
		if up := nic.LinkUp(); up != nic.carrier {
			nic.carrier = up
			if up {
				seed := read(timer) ^ uint32(nic.mac[5])<<24 ^ uint32(nic.mac[4])<<16
				network.StartDHCP(&nic, nic.mac, seed, now)
			} else {
				network.Init(nil, netstack.Config{}, 0)
			}
		}
	}
	if !nic.carrier {
		return
	}
	network.Poll(now)
	for i := 0; i < 4; i++ {
		frame := nic.Receive()
		if len(frame) == 0 {
			return
		}
		network.Input(frame)
	}
}

func waitNetwork(ms uint64) {
	end := millis() + ms
	for !network.Up() && millis() < end {
		serviceNetwork()
	}
}

func printIP(ip netstack.IP) {
	for i := 24; i >= 0; i -= 8 {
		if i != 24 {
			put('.')
		}
		number(uint32(byte(ip >> i)))
	}
}

func printAddress() {
	if !nic.carrier {
		text("Ethernet waiting for link. Check the cable, then type net.\n")
	} else if network.Up() {
		text("Ethernet ready    ")
		printIP(network.Address)
		text("  (DHCP)\n")
	} else {
		text("Ethernet waiting for DHCP. Type net to check.\n")
	}
}

func networkCommand(cmd, arg, _ []byte) {
	if nic.ethernet == nil {
		text("Ethernet unavailable\n")
		return
	}
	serviceNetwork()
	if string(cmd) == "net" {
		text("eth0  ")
		const hex = "0123456789abcdef"
		for i, b := range nic.mac {
			if i > 0 {
				put(':')
			}
			put(hex[b>>4])
			put(hex[b&15])
		}
		put('\n')
		printAddress()
		if network.Up() {
			text("Mask ")
			printIP(network.Mask)
			text("  gateway ")
			printIP(network.Gateway)
			text("  DNS ")
			printIP(network.DNS)
			put('\n')
		}
		text("RX ")
		number(uint32(network.Received))
		text("  TX ")
		number(uint32(network.Sent))
		text("  dropped ")
		number(uint32(network.Dropped))
		put('\n')
		return
	}
	waitNetwork(1500)
	if !network.Up() {
		printAddress()
		return
	}
	ip := resolve(arg)
	if ip == 0 {
		if !network.Up() {
			printAddress()
		} else {
			text("no IPv4 address\n")
		}
		return
	}
	if string(cmd) == "ping" {
		ping(ip)
	} else {
		printIP(ip)
		put('\n')
	}
}

func ping(ip netstack.IP) {
	i, err := network.Open(netstack.ICMP)
	if err != 0 {
		text("no available socket\n")
		return
	}
	var b [32]byte
	b[0], b[7] = 8, 1
	copy(b[8:], "Capybara")
	start := millis()
	_, err = network.Write(i, b[:], netstack.Endpoint{IP: ip})
	for err == 0 && millis()-start < 2500 {
		serviceNetwork()
		if !network.Valid(i) {
			printAddress()
			return
		}
		n, from, result := network.Read(i, b[:])
		if result == netstack.Again {
			continue
		}
		if result != 0 {
			break
		}
		if from.IP == ip && n == len(b) && b[0] == 0 && b[7] == 1 && string(b[8:16]) == "Capybara" {
			network.Close(i)
			text("reply from ")
			printIP(ip)
			text("  ")
			number(uint32(millis() - start))
			text(" ms\n")
			return
		}
	}
	network.Close(i)
	text("no reply from ")
	printIP(ip)
	put('\n')
}

func resolve(name []byte) netstack.IP {
	if string(name) == "gateway" {
		return network.Gateway
	}
	if ip := netstack.ParseIP(name); ip != 0 {
		return ip
	}
	if network.DNS == 0 {
		return 0
	}
	var query [272]byte
	var answer [512]byte
	length := netstack.DNSQuery(query[:], name, uint16(read(timer)))
	if length == 0 {
		return 0
	}
	i, err := network.Open(netstack.UDP)
	if err != 0 {
		return 0
	}
	server := netstack.Endpoint{IP: network.DNS, Port: 53}
	var ip netstack.IP
	for attempt := 0; attempt < 2 && ip == 0; attempt++ {
		if _, err = network.Write(i, query[:length], server); err != 0 {
			break
		}
		end := millis() + 1200
		for millis() < end {
			serviceNetwork()
			if !network.Valid(i) {
				return 0
			}
			n, from, result := network.Read(i, answer[:])
			if result == netstack.Again {
				continue
			}
			if result != 0 {
				break
			}
			if from == server && n >= 12 && answer[0] == query[0] && answer[1] == query[1] {
				ip = netstack.DNSAnswer(query[:length], answer[:n])
				break
			}
		}
	}
	network.Close(i)
	return ip
}
