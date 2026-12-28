//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/terminal"
)

// The Pi's host console has a large heading on the overview. The first line
// belongs to the real terminal, even before the first keystroke. Moving it
// to the top changes neither Zsh's window size nor the input it receives.
type displayMode byte

const (
	compact displayMode = iota
	startingStorage
	startingNetwork
	firstPrompt
)

type hostPanel struct {
	mode        displayMode
	address     netstack.IP
	online, ssh bool
}

var hdmi struct {
	model, memory, mhz  uint64
	serialOnly, painted bool
	next                uint64
	panel, drawn        hostPanel
}

// bootDetail sends routine startup text to the serial console and crash
// record. Errors and setup questions use the normal path to both displays.
func bootDetail(print func()) {
	hdmi.serialOnly = hasHostShell()
	print()
	hdmi.serialOnly = false
}

// Report the current step before possibly slow device discovery. Once a
// diagnostic has reached the terminal, leave the entire screen to it.
func showBootStep(mode displayMode) {
	if !hasHostShell() || pixels.base == 0 || screen.Row != 0 || screen.Column != 0 {
		return
	}
	hdmi.panel.mode = mode
	screen.Changed = true
	if mode == firstPrompt {
		hdmi.next = 0 // include the current address and SSH state immediately
	} else {
		drawScreen()
	}
}

// Snapshot network state under the kernel lock. DHCP and SSH may finish
// after the prompt appears, even when nobody has touched the keyboard.
func refreshPanel(now uint64) {
	if now < hdmi.next {
		return
	}
	hdmi.next = now + frequency()/4
	next := hostPanel{mode: hdmi.panel.mode, address: network.Address, online: link != nil}
	next.ssh = next.mode == firstPrompt && network.Up() && sshReady()
	if next != hdmi.panel {
		hdmi.panel = next
		screen.Changed = true
	}
}

func (p *displayPixels) label(x, y, scale int, ink, paper uint32, b []byte) {
	for _, ch := range b {
		p.glyph(x, y, scale, ch, ink, paper)
		x += terminal.CellWidth * scale
	}
}

func (d hostPanel) access(line *eventLine) string {
	title := "Ethernet"
	switch {
	case d.mode == startingStorage:
		line.text("Checking storage")
		return "Boot"
	case d.mode == startingNetwork:
		line.text("Starting network")
		return "Boot"
	case d.address != 0:
		if d.mode == firstPrompt && d.ssh {
			line.text(shell.SSHCommandPrefix)
			title = "Remote access"
		}
		for i := 24; i >= 0; i -= 8 {
			if i != 24 {
				line.text(".")
			}
			line.number(uint64(byte(d.address >> i)))
		}
	case d.online:
		line.text("Waiting for DHCP")
	default:
		line.text("Offline")
	}
	return title
}

func (p *displayPixels) drawPanel() {
	d := hdmi.panel
	if hdmi.painted && d == hdmi.drawn {
		return
	}
	s := p.scale
	w, h := terminal.CellWidth*s, terminal.CellHeight*s
	split := p.height * 9 / 16
	if (d.mode == compact) != (hdmi.drawn.mode == compact) && hdmi.painted {
		p.clear()
	}
	if d.mode != compact && hdmi.drawn.mode == compact {
		p.fill(split, p.height, amber)
	}
	hdmi.drawn, hdmi.painted = d, true
	var build, machine, access eventLine
	build.text("Build ")
	build.text(version)
	machine.text("Raspberry Pi ")
	machine.number(hdmi.model)
	title := d.access(&access)
	if d.mode == compact {
		p.fill(0, 3*h, amber)
		p.label(p.left, h, s, displayPaper, amber, hostBytes("Capybara OS"))
		machine.text("   /   ")
		machine.bytes(access.data[:access.n])
		x := p.width - p.left - machine.n*w
		if p.left+(16+build.n)*w < x {
			p.label(p.left+15*w, h, s, displayPaper, amber, build.data[:build.n])
		}
		p.label(x, h, s, displayPaper, amber, machine.data[:machine.n])
		return
	}

	x, y := p.width/16, p.height/9
	p.label(x, y, 2*s, displayInk, displayPaper, hostBytes("Capybara OS"))
	p.label(x+26*w, y+8*s, s, amber, displayPaper, build.data[:build.n])
	machine.text("   /   " + archName)
	p.label(x, y+4*h, s, displayInk, displayPaper, machine.data[:machine.n])
	var spec eventLine
	spec.number(hdmi.memory)
	spec.text(" GiB memory")
	if hdmi.mhz != 0 {
		for spec.n < 17 {
			spec.text(" ")
		}
		spec.text("/   ")
		spec.number(hdmi.mhz)
		spec.text(" MHz")
	}
	p.label(x, y+6*h, s, displayInk, displayPaper, spec.data[:spec.n])

	// Never repaint the prompt below this band when SSH becomes ready.
	p.fill(split+3*h, split+7*h, amber)
	p.label(x, split+3*h, s, displayPaper, amber, hostBytes(title))
	p.label(x, split+5*h, 2*s, displayPaper, amber, access.data[:access.n])
	if d.mode == firstPrompt {
		const hint = "F2  Recovery"
		p.label(p.width-x-len(hint)*w, p.height-4*h, s, displayPaper, amber, hostBytes(hint))
	}
}
