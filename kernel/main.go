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
	devices.Watch(keyOnUSB, keyChanged)
	bootDetail(func() { printText("\nCapybara OS  /  " + archName + "\n") })
	var boot eventLine
	boot.text("Capybara OS  /  " + archName + "  /  ")
	boot.text(version)
	boot.record()
	tellCrash()
	showBootStep(startingStorage)
	var mainDisk eventLine
	if d, msg := initStorage(); msg != "" {
		mainDisk.text(msg)
		mainDisk.warning = true
	} else if msg := mountVolume(d); msg != "" {
		mainDisk.text(msg)
		mainDisk.warning = true
	} else {
		mainDisk.text(diskName())
		mainDisk.text("  /  ")
		mainDisk.filesystem(volume)
		if newCard() && store.Format(disk) == fs.OK {
			mainDisk.text(", first start")
		}
		store.mount(&mainDisk)
		if err := volume.MoveSettings(); err != fs.OK && !volume.ReadOnly() {
			var line eventLine
			line.text("The settings of this machine cannot move to /etc: ")
			line.text(err.String())
			line.warning = true
			line.record()
		}
		migrateAccess()
	}
	mainDisk.diskNotice(false)
	saveCrash()
	readStop()
	loadLayout()
	working()
	showBootStep(startingNetwork)
	if msg := initLink(); msg != "" {
		initLoopback()
		printText(msg)
		printText("\n\n")
	} else {
		bootDetail(func() {
			printText(nicName())
			printText("  /  ")
			if network.Up() {
				printIP(network.Address)
			} else {
				printText("waiting for DHCP")
			}
			printText("\n\n")
		})
	}
	toBegin = wantsPassword()
	console.FS, console.Put, console.Network, console.Machine = volume, put, networkCommand, machineCommand
	console.Find, console.Mounts, console.Busy = volumeOf, listMounts, activeSettings
	console.Media, console.Now = externalPath, fileTime
	for i, name := range guestNames {
		if load32(bootGuestSize) != 0 && load32(bootGuests)>>i&1 != 0 {
			console.Guests[i] = name
		}
	}
	console.Wifi = devices.MatchRadio != nil
	remoteShell.Wifi = console.Wifi
	console.HostShell = hasHostShell()
	remoteShell.HostShell = console.HostShell
	remoteShell.Guests = console.Guests
	working()
	startCPUs()
	if crashRow < recovery.MaxRow {
		startConfigured(false)
	}
	if toBegin && awaitCloud() {
		toBegin = wantsPassword()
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
	// Drain buffered writes on an orderly stop.
	if store != nil && store.pending != nil {
		store.Lock()
		store.Unlock()
	}
	stopConnectX()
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
