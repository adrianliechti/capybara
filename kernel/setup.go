//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/recovery"
	"github.com/adrianliechti/capybara/internal/shell"
)

// The machine has one password, for its management service. At the first start,
// and with the command password, a program asks for it on the console: see
// internal/password. The kernel only has the file with its record, from which
// nobody can tell the password.
const (
	passwordFile = "password"
	keyboardFile = "keyboard" // the name of the layout

	keyNews = 12 // Ctrl-L tells the program that a keyboard came or went
)

// toBegin is true at the first start, until the program has asked.
var toBegin bool

// wantsPassword tells whether this is the first start, or nobody has chosen a
// password so far. Without a disk of its own, the machine could not keep one.
func wantsPassword() bool {
	return volume.Mounted() && !volume.ReadOnly() && load32(bootToolSize) != 0 && !hasFile(passwordFile)
}

// askPassword gives the console to the program.
func askPassword(first bool) bool {
	when := []byte("again")
	if first {
		when = []byte("first")
		pendingInput.head = pendingInput.tail // it was not for this question
	}
	p := launch([]byte("password"), nil, []byte("password"), when)
	if p == nil {
		return false
	}
	p.attach()
	return true
}

// begin gives the console to the guest that is to have it, or to the shell.
func begin() {
	toBegin = false
	var name [16]byte
	n, first := 0, load32(bootMode)
	if first != 0 && first <= uint32(len(guestNames)) {
		n = copy(name[:], guestNames[first-1])
	}
	if crashRow < recovery.MaxRow {
		if n != 0 && startGuest(name[:n], true) {
			return
		}
		if n == 0 && hasHostShell() && volume.Mounted() && !volume.Damaged() && startLocalShell() {
			return
		}
	}
	console.Prompt()
}

// Enter only on the initial handoff or an explicit recovery command.
// Leaving Zsh always returns control to the independent Go console.
func startLocalShell() bool {
	p := launch([]byte("zsh"), []byte("guest=native image=zsh"), []byte("terminal"), nil)
	if p == nil {
		return false
	}
	p.tool = false
	if screen.Rows != 0 && screen.Columns != 0 {
		p.window[0], p.window[1] = uint16(screen.Rows), uint16(screen.Columns)
	}
	p.attach()
	return true
}

// asked goes on after the program has ended.
func (p *process) asked() {
	failed, had := p.exitCode != 0, attached == p
	p.remove()
	if failed {
		printText("The password did not change.\n")
	}
	if toBegin {
		put('\n')
		begin()
	} else if had {
		console.Prompt()
	}
}

// loadLayout has the keyboard mean what somebody chose.
func loadLayout() {
	if name, err := volume.Read([]byte(keyboardFile)); err == fs.OK {
		devices.SetLayout(name)
	}
}

func keyboardCommand(args []byte) {
	name, extra := shell.Word(args)
	extra, _ = shell.Word(extra)
	if len(name) != 0 {
		if len(extra) != 0 || !devices.SetLayout(name) {
			printText("usage: keyboard [us|uk|de|ch]\n")
			return
		}
		if err := volume.Write([]byte(keyboardFile), name, false); err != fs.OK {
			printError(err)
			return
		}
	}
	printText("The USB keyboard has the layout ")
	printText(devices.Layout())
	printText(".\n")
}
