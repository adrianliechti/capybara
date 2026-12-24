//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
)

var (
	disk    virtioDisk
	volume  fs.Volume
	console shell.Shell
)

func main() {
	initMemory()
	initConsole()
	rng.init(4, 0)
	printText("\nCapybara OS  /  " + archName + "\n")
	if msg := disk.init(); msg != "" {
		printText(msg)
	} else if err := volume.Mount(&disk); err != fs.OK {
		printText(err.String())
	} else {
		printText("VirtIO block  /  WFS1 mounted")
		if volume.ReadOnly() {
			printText(" read-only")
		}
		mountStore()
	}
	put('\n')
	if msg := nic.init(); msg != "" {
		printText(msg)
	} else {
		printText("VirtIO network  /  ")
		printIP(network.Address)
	}
	printText("\nType help for commands.\n\n")
	console.FS, console.Put, console.Network, console.Machine = &volume, put, networkCommand, machineCommand
	initRemote()
	autostart()
	name := []byte("roomette")
	if load32(bootMode) == bootDebian {
		name = []byte("debian")
	}
	if load32(bootMode) == 0 || !startGuest(name, true) {
		console.Prompt()
	}
	for {
		if action := console.Feed(get()); action == shell.PowerOff || action == shell.Reboot {
			powerAction(action)
		}
	}
}

func powerAction(action shell.Action) {
	if action == shell.PowerOff {
		printText("Powering off.\n")
		power(systemOff)
	}
	printText("Rebooting.\n")
	power(systemReset)
}
