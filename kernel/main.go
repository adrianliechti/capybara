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
	initConsole()
	initMemory()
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
	}
	put('\n')
	if msg := nic.init(); msg != "" {
		printText(msg)
	} else {
		printText("VirtIO network  /  ")
		printIP(network.Address)
	}
	printText("\nType help for commands.\n\n")
	console.FS, console.Put, console.Network = &volume, put, networkCommand
	if mode := load32(bootMode); mode == bootBusyBox || mode == bootDebian {
		runRoomette(mode == bootDebian)
	}
	console.Prompt()
	for {
		switch action := console.Feed(get()); action {
		case shell.PowerOff:
			printText("Powering off.\n")
			power(systemOff)
		case shell.Reboot:
			printText("Rebooting.\n")
			power(systemReset)
		case shell.Roomette, shell.Debian:
			runRoomette(action == shell.Debian)
			console.Prompt()
		}
	}
}
