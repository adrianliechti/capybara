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
	volume  *fs.Volume
	console shell.Shell
)

func main() {
	// This is outside of the image, so a reboot leaves the old state there. A
	// copy of all of it could use unaligned accesses, which need the MMU.
	c := thisCPU()
	at := unsafe.Offsetof(c.irqs)
	clear(bytesOf(uintptr(unsafe.Pointer(c))+at, unsafe.Sizeof(*c)-at))
	c.irqs = irqSerial // bytes can wait in the UART already
	serialQueue.buffer = (*[serialSize]byte)(unsafe.Pointer(uintptr(kernelEnd)))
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
		migrateAccess()
	}
	put('\n')
	saveCrash()
	readStop()
	loadLayout()
	working()
	if msg := initLink(); msg != "" {
		initLoopback()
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
	put('\n')
	if toBegin = wantsPassword(); toBegin {
		put('\n')
	} else {
		printHint() // before guests that take long to start
	}
	console.FS, console.Put, console.Network, console.Machine = volume, put, networkCommand, machineCommand
	console.Find, console.Mounts, console.Busy = volumeOf, listMounts, activeSettings
	console.Media, console.Now = externalPath, fileTime
	for i, name := range guestNames {
		if load32(bootGuestSize) != 0 && load32(bootGuests)>>i&1 != 0 {
			console.Guests[i] = name
		}
	}
	remoteShell.Guests = console.Guests
	working()
	startCPUs()
	if crashRow < recovery.MaxRow {
		autostart()
	}
	if !toBegin || !askPassword(true) {
		begin()
	}
	greeted = true
	for {
		if action := console.Feed(get()); action == shell.PowerOff || action == shell.Reboot {
			if !preparePower(action) {
				console.Prompt()
				continue
			}
			powerAction(action)
		}
	}
}

// greeted is true once the shell or a guest has the console.
var greeted bool

func mountVolume(d block.Device) string {
	drives.Device = d
	disk = &drives
	return store.mountFiles(disk, volume)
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
