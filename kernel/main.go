//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
)

var (
	disk    block.Device // nil without one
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
	startRandom()
	initTime()
	initDiskBuffers()
	printText("\nCapybara OS  /  " + archName + "\n")
	if d, msg := initStorage(); msg != "" {
		printText(msg)
	} else if msg := mountVolume(d); msg != "" {
		printText(msg)
	} else {
		printText(diskName())
		printText("  /  WFS2 mounted")
		if volume.ReadOnly() {
			printText(" read-only")
		}
		if volume.Damaged() {
			printText(", files are missing because the disk is damaged")
		}
		if newCard() && store.Format(disk) == fs.OK {
			printText(", first start")
		}
		store.mount()
	}
	put('\n')
	if msg := initLink(); msg != "" {
		printText(msg)
	} else {
		printText(nicName())
		printText("  /  ")
		if network.Up() {
			printIP(network.Address)
		} else {
			printText("waiting for DHCP")
		}
	}
	printText("\nType help for commands.\n\n")
	console.FS, console.Put, console.Network, console.Machine = &volume, put, networkCommand, machineCommand
	if len(units) != 0 {
		console.Find = volumeOf
	}
	console.Guest = bundledGuest()
	startCPUs()
	initRemote()
	autostart()
	var name [16]byte
	n := copy(name[:], console.Guest)
	if load32(bootMode) == 0 || !startGuest(name[:n], true) {
		console.Prompt()
	}
	greeted = true
	for {
		if action := console.Feed(get()); action == shell.PowerOff || action == shell.Reboot {
			powerAction(action)
		}
	}
}

// greeted is true once the shell or a guest has the console.
var greeted bool

func mountVolume(d block.Device) string {
	drives.Device = d
	disk = &drives
	return store.mountFiles(disk, &volume)
}

func powerAction(action shell.Action) {
	if action == shell.PowerOff {
		printText("Powering off.\n")
		power(systemOff)
	}
	printText("Rebooting.\n")
	power(systemReset)
}
