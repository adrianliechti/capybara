//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/shell"
)

// Plain TCP for netcat on a trusted LAN. One code line, then one command
// per line. No Telnet negotiation, server-side echo or encryption.
const remotePort = 2323

var remote struct {
	code                            uint32 // zero while disabled
	listener, client                int
	deadline                        uint64
	entered                         uint32
	digits                          int
	ready, skipLF, closing, capture bool
	console                         shell.Shell

	// Process one command at a time. Keep unread input and a complete
	// response (even a maximum-size cat) while the TCP window is full.
	in         [512]byte
	pos, end   int
	out        [fs.MaxSize + 1024]byte
	sent, size int
}

func remoteCommand(arg []byte) {
	if string(arg) == "off" {
		usbRemotePending = false
	}
	if remote.code != 0 && !network.Valid(remote.listener) {
		remote.code = 0
	}
	if string(arg) == "off" && remote.code != 0 {
		disconnect()
		network.Close(remote.listener)
		remote.code = 0
	}
	if string(arg) == "on" && remote.code == 0 {
		if !network.Up() {
			networkCommand([]byte("net"), nil, nil)
			return
		}
		i, err := network.Open(netstack.TCP)
		if err != 0 {
			text("no available socket\n")
			return
		}
		if network.Bind(i, netstack.Endpoint{Port: remotePort}) != 0 || network.ListenLocal(i) != 0 {
			network.Close(i)
			text("cannot start remote console\n")
			return
		}
		remote.listener, remote.client = i, -1
		// This timer-derived code discourages accidental connections.
		// It is predictable and travels in the clear.
		remote.code = 100000 + read(timer)%900000
	}
	if remote.code == 0 {
		text("Remote off. Type remote on to enable.\n")
		return
	}
	text("Remote on (plain TCP, trusted LAN only)\nMac: nc ")
	printIP(network.Address)
	put(' ')
	number(remotePort)
	text("\nCode: ")
	number(remote.code)
	put('\n')
	if remote.client >= 0 {
		if peer, err := network.Peer(remote.client); err == 0 {
			text("Client: ")
			printIP(peer.IP)
			put('\n')
		}
	}
}

func disconnect() {
	if remote.client >= 0 && network.Valid(remote.client) {
		network.Close(remote.client)
	}
	remote.client = -1
}

func remotePut(b byte) {
	if remote.size < len(remote.out) {
		remote.out[remote.size] = b
		remote.size++
	}
}

func remoteNetwork(cmd, arg, file []byte) {
	// The single CPU only polls the remote console in the outer loop.
	// A ping or DNS wait can service packets without re-entering the shell.
	remote.capture = true
	networkCommand(cmd, arg, file)
	remote.capture = false
}

func remoteUSB() {
	remote.capture = true
	printUSBStatus()
	remote.capture = false
}

func remoteByte(b byte, now uint64) {
	if remote.skipLF {
		remote.skipLF = false
		if b == '\n' {
			return
		}
	}
	if !remote.ready {
		if b != '\r' && b != '\n' {
			if b < '0' || b > '9' || remote.digits >= 6 {
				remote.digits = 7
			} else {
				remote.entered = remote.entered*10 + uint32(b-'0')
				remote.digits++
			}
			return
		}
		if remote.digits != 6 || remote.entered != remote.code {
			remote.size = copy(remote.out[:], "Wrong code.\n")
			remote.closing = true
			return
		}
		remote.ready, remote.skipLF = true, b == '\r'
		remote.console.Prompt()
	} else if remote.console.Feed(b) == shell.Disconnect {
		remote.size = copy(remote.out[:], "Bye.\n")
		remote.closing = true
	}
	remote.deadline = now + 15*60*1000
}

func pollRemote() {
	if remote.code == 0 {
		return
	}
	// Losing the link or the lease invalidates every socket. Require a
	// fresh local opt-in even when the next DHCP lease has the same IP.
	if !network.Valid(remote.listener) {
		remote.code = 0
		return
	}
	now := millis()
	if remote.client < 0 {
		i, err := network.Accept(remote.listener)
		if err != 0 {
			return
		}
		remote.client, remote.deadline = i, now+30000
		remote.console = shell.Shell{FS: &volume, Standalone: true, LineMode: true, Put: remotePut, Network: remoteNetwork, USB: remoteUSB}
		remote.entered, remote.digits, remote.ready, remote.skipLF, remote.closing = 0, 0, false, false, false
		remote.pos, remote.end, remote.sent = 0, 0, 0
		remote.size = copy(remote.out[:], "Capybara OS (plain TCP)\nCode: ")
	}
	i := remote.client
	if network.Status(i) != 0 || now >= remote.deadline {
		disconnect()
		return
	}
	if remote.sent < remote.size {
		n, err := network.Write(i, remote.out[remote.sent:remote.size], netstack.Endpoint{})
		if err != 0 && err != netstack.Again {
			disconnect()
			return
		}
		remote.sent += n
		if remote.sent < remote.size {
			return
		}
		remote.sent, remote.size = 0, 0
		if remote.closing {
			disconnect()
			return
		}
	}
	if remote.pos == remote.end {
		n, _, err := network.Read(i, remote.in[:])
		if err == netstack.Again {
			return
		}
		if err != 0 || n == 0 {
			disconnect()
			return
		}
		remote.pos, remote.end = 0, n
	}
	for remote.pos < remote.end && remote.size == 0 {
		b := remote.in[remote.pos]
		remote.pos++
		remoteByte(b, now)
	}
}
