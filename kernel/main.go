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
	// This is outside of the image, so a reboot leaves the old state there.
	c := thisCPU()
	*c = processor{g: c.g, tls: c.tls, irqs: irqSerial} // bytes can wait in the UART already
	initMemory()
	lock() // exclusive accesses need the MMU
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
	startCPUs()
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
