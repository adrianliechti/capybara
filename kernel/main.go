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
	initRecovery()
	initRemote()
	printText("\nCapybara OS  /  " + archName + "\n")
	tellCrash()
	if d, msg := initStorage(); msg != "" {
		printText(msg)
	} else if err := mountVolume(d); err != fs.OK {
		printText(err.String())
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
		mountStore()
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
	for {
		if action := console.Feed(get()); action == shell.PowerOff || action == shell.Reboot {
			powerAction(action)
		}
	}
}

func mountVolume(d block.Device) fs.Result {
	disk = initDisk(d)
	chunks := fs.StoreChunks(disk.Sectors())
	const table = fs.Memory
	n := (table + uint64(chunks)*(fs.ExtendWords*8+4) + blockSize - 1) / blockSize
	at := frames.Run(int(n))
	if at == 0 {
		panicText("no memory")
	}
	memory := physicalMemory(at, n*blockSize)
	volume.Guard = guardStore
	if chunks != 0 {
		words := unsafe.Pointer(&memory[table])
		largeFiles.used = unsafe.Slice((*uint64)(words), chunks*fs.ExtendWords)
		largeFiles.chunks = unsafe.Slice((*uint32)(unsafe.Add(words, chunks*fs.ExtendWords*8)), chunks)
	}
	return volume.Mount(disk, memory[:table])
}

// Files that are larger than 64 KiB are in the volume store.
var largeFiles struct {
	used   []uint64
	chunks []uint32
}

func guardStore(on bool) {
	if on {
		lockStore()
	} else {
		unlockStore()
	}
}

func powerAction(action shell.Action) {
	keep(recovery.Ended)
	if action == shell.PowerOff {
		printText("Powering off.\n")
		power(systemOff)
	}
	printText("Rebooting.\n")
	power(systemReset)
}
