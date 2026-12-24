//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/recovery"
	"github.com/adrianliechti/capybara/internal/shell"
)

var (
	disk    block.Device // nil without one
	volume  fs.Volume
	console shell.Shell
)

func main() {
	// This is outside of the image, so a reboot leaves the old state there. A
	// copy of all of it could use unaligned accesses, which need the MMU.
	c := thisCPU()
	at := unsafe.Offsetof(c.irqs)
	clear(bytesOf(uintptr(unsafe.Pointer(c))+at, unsafe.Sizeof(*c)-at))
	c.irqs = irqSerial // bytes can wait in the UART already
	initMemory()
	lock() // exclusive accesses need the MMU
	initConsole()
	startRandom()
	initTime()
	initDiskBuffers()
	initRecovery()
	initHealth()
	initRemote()
	printText("\nCapybara OS  /  " + archName + "\n")
	tellCrash()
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
	saveCrash()
	readStop()
	working()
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
	working()
	startCPUs()
	if crashRow < recovery.MaxRow {
		autostart()
	}
	var name [16]byte
	n := copy(name[:], console.Guest)
	if load32(bootMode) == 0 || crashRow >= recovery.MaxRow || !startGuest(name[:n], true) {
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
	if action == shell.Reboot {
		tryNext()
	}
	keep(recovery.Ended)
	if action == shell.PowerOff {
		printText("Powering off.\n")
		power(systemOff)
	}
	printText("Rebooting.\n")
	if updates.try != 0 {
		tellFirmware()
	}
	power(systemReset)
}
