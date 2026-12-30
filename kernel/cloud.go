//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
)

// A server in a cloud gets its SSH keys and its name from there. A program does
// that before SSH starts, at the first start of each server, see internal/cloud
// and guest/cloud.go. The kernel only knows from the firmware where it runs.
const (
	cloudFile = "cloud.id" // the serial number of the server that is set up
	nameFile  = "hostname"

	metadataIP = netstack.IP(169<<24 | 254<<16 | 169<<8 | 254)
)

var firmware struct {
	vendor, serial [64]byte
}

var cloud struct {
	asked  bool // at this start
	active bool
	name   [64]byte // of this machine
	size   int
}

func nameOf64(b *[64]byte) []byte {
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	return b[:n]
}

// firmwareBytes is what the firmware left at an address, or nil.
func firmwareBytes(addr, size uint64) []byte {
	if addr == 0 || size == 0 || size > 1<<20 || addr>>30 >= 510 || (addr+size-1)>>30 != addr>>30 || bootTable(directL1)[addr>>30] == 0 {
		return nil
	}
	return physicalMemory(addr, size)
}

// readFirmware finds the maker and the serial number of the machine, which are
// in the structure of type 1 of SMBIOS.
func readFirmware() {
	entry := firmwareBytes(uint64(load32(bootSMBIOS))|uint64(load32(bootSMBIOS+4))<<32, 32)
	if entry == nil {
		return
	}
	var table []byte
	switch {
	case string(entry[:5]) == "_SM3_":
		table = firmwareBytes(field64(entry, 16), uint64(field32(entry, 12)))
	case string(entry[:4]) == "_SM_":
		table = firmwareBytes(uint64(field32(entry, 24)), uint64(entry[22])|uint64(entry[23])<<8)
	}
	for at := 0; at+4 <= len(table); {
		kind, size := table[at], int(table[at+1])
		if size < 4 || at+size > len(table) || kind == 127 {
			return
		}
		texts := at + size
		end := texts
		for end+1 < len(table) && (table[end] != 0 || table[end+1] != 0) {
			end++
		}
		if kind == 1 && size >= 8 {
			firmwareText(&firmware.vendor, table[texts:end], table[at+4])
			firmwareText(&firmware.serial, table[texts:end], table[at+7])
			return
		}
		at = end + 2
	}
}

// firmwareText copies one of the texts behind a structure. They count from one.
// One that is too long stays empty rather than being another.
func firmwareText(dst *[64]byte, texts []byte, number byte) {
	for at := 0; number != 0 && at < len(texts); number-- {
		end := at
		for end < len(texts) && texts[end] != 0 {
			end++
		}
		if number == 1 {
			if end-at < len(dst) {
				copy(dst[:], texts[at:end])
			}
			return
		}
		at = end + 1
	}
}

// inCloud has the names of the adapters in internal/cloud.
func inCloud() bool {
	return onPC() && firmware.serial[0] != 0 && string(nameOf64(&firmware.vendor)) == "Hetzner"
}

// superviseCloud returns true while SSH has to wait.
func superviseCloud() bool {
	if cloud.active {
		return true
	}
	if cloud.asked || !inCloud() || !volume.Mounted() || volume.ReadOnly() || load32(bootToolSize) == 0 {
		return false
	}
	if id, err := volume.Read([]byte(cloudFile)); err == fs.OK && string(id) == string(nameOf64(&firmware.serial)) {
		cloud.asked = true
		return false
	}
	if !network.Up() {
		return true
	}
	capture.active, capture.size = true, 0 // no messages on the console
	cloud.asked = true
	cloud.active = launch([]byte("cloud"), nil, []byte("cloud"), []byte("join")) != nil
	capture.active = false
	return cloud.active
}

// awaitCloud gives a new server time to get its keys, before the console asks
// for a password that it may not need. A key on the console ends the wait.
func awaitCloud() bool {
	if !inCloud() {
		return false
	}
	printText("Waiting for the SSH keys of this server. Press Enter to go on without them.\n")
	// The program gives up after a minute. The network may take a moment too.
	end := counter() + 75*frequency()
	for (cloud.active || !cloud.asked) && !typed() && counter() < end {
		working()
		step()
	}
	return true
}

// joinedCloud goes on after the program has ended. What it said, one line, is
// for the event log, which Zsh can show too.
func (p *process) joinedCloud() {
	var line eventLine
	line.text("Cloud setup")
	if line.warning = p.exitCode != 0; line.warning {
		line.text(" failed")
	}
	line.text(": ")
	for at := p.logged - min(p.logged, consoleOutput, 256); at < p.logged; at++ {
		if b := p.log[at%consoleOutput]; b >= ' ' && b <= '~' {
			line.data[line.n] = b
			line.n++
		}
	}
	line.record()
	p.remove()
	cloud.active, cloud.size, sshCheck = false, 0, 0
	nameNetwork()
}

// hostName is what the machine calls itself.
func hostName() []byte {
	if cloud.size == 0 {
		cloud.size = copy(cloud.name[:], "capybara")
		if volume.Mounted() {
			if name, err := volume.Read([]byte(nameFile)); err == fs.OK && len(name) != 0 && len(name) < len(cloud.name) {
				cloud.size = copy(cloud.name[:], name)
			}
		}
	}
	return cloud.name[:cloud.size]
}

func nameNetwork() {
	clear(network.Name[:])
	copy(network.Name[:], hostName())
}

// hasKeys tells whether SSH keys open the machine.
func hasKeys() bool {
	e, err := volume.Stat([]byte(".ssh/authorized_keys"))
	return err == fs.OK && e.Size != 0
}

// mayAskCloud keeps programs of guests away from what a cloud tells a server,
// which can have secrets. Roomette does the same for its guests.
func (p *process) mayAskCloud() bool {
	return !inCloud() || p.admin || p.tool || p.hostShell()
}
