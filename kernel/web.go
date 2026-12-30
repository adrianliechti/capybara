//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
)

// The web console is a process of its own, so that neither its load nor its
// end disturbs SSH. It is off until somebody turns it on.
const (
	webPort = 8443
	webMode = "web.mode" // on or off, persists across restarts
)

func webProcess() *process {
	for _, p := range processes {
		if p != nil && p.web {
			return p
		}
	}
	return nil
}

func webEnabled() bool {
	if !hasFile(passwordFile) {
		return false
	}
	mode, err := volume.Read([]byte(webMode))
	return err == fs.OK && string(mode) == "on"
}

func webReady() bool {
	return webProcess() != nil && network.Listens(webPort)
}

func superviseWeb() {
	if volume.Mounted() && network.Up() && load32(bootToolSize) != 0 && webProcess() == nil && webEnabled() {
		capture.active, capture.size = true, 0 // no messages on the console
		launch([]byte("webd"), nil, []byte("web"), []byte("8443"))
		capture.active = false
	}
}

func webCommand(args []byte) {
	op, extra := shell.Word(args)
	if len(extra) != 0 || len(op) != 0 && string(op) != "on" && string(op) != "off" {
		commandError("usage: web [on|off]\n")
		return
	}
	if len(op) != 0 {
		if string(op) == "on" && !hasFile(passwordFile) {
			commandError("The machine has no password yet. Choose one with the command password.\n")
			return
		}
		if err := volume.Write([]byte(webMode), op, false); err != fs.OK {
			printError(err)
			return
		}
		sshCheck = 0
		if p := webProcess(); p != nil && string(op) == "off" {
			if p == caller || caller != nil && caller.hostShell() && caller.host.owner == p.pid {
				p.exited = true
			} else {
				p.end()
			}
		}
	}
	if !webEnabled() {
		printText("The web console is off. Start it with web on.\n")
		return
	}
	if !webReady() || !network.Up() {
		printText("The web console is starting. Type web for the address or log webd for errors.\n")
		return
	}
	printText("Web console:  https://")
	printIP(network.Address)
	printText(":8443\nCompare the SHA-256 fingerprint of the certificate before logging in:\n")
	hash, _ := volume.Read([]byte("web.print"))
	printBytes(hash)
	put('\n')
}
