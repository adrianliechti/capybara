//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/hostboot"
	"github.com/adrianliechti/capybara/internal/vm"
)

var programs hostboot.Images
var damagedPrograms bool

func hasHostShell() bool { return programs[0] != nil }

func (p *process) hostShell() bool { return p.host != nil }

// Called after the MMU is on, before any frame above elfBase can be used.
// The allocator reserves the whole expanded region. Only the launcher's
// exact prefix is visible to Mola and Timmy through /proc/self/exe.
func unpackPrograms(end uint64) {
	n := int(load32(bootGuestSize))
	if n == 0 {
		return
	}
	// Unpack also uses the far end of the staging area for scratch.
	// On a small QEMU machine that area can end before elfLimit.
	end = min(end, elfLimit)
	if end <= elfBase || uint64(n) > end-elfBase {
		damagedPrograms = true
		store32(bootGuestSize, 0)
		return
	}
	arena := physicalMemory(kernelPhysical(elfBase), end-elfBase)
	if !hostboot.Packed(arena[:n]) {
		return
	}
	damagedPrograms = true
	store32(bootGuestSize, 0)
	images, size := hostboot.Unpack(arena, n)
	if size == 0 {
		return
	}
	for _, image := range images {
		var exe vm.Image
		if !exe.ParseMachine(image, elfMachine) || len(exe.Interpreter) != 0 {
			return
		}
	}
	programs = images
	store32(bootGuestSize, uint32(size))
	damagedPrograms = false
}

func hostBytes(name string) []byte { return unsafe.Slice(unsafe.StringData(name), len(name)) }

func hostProgram(name []byte) []byte {
	if !hasHostShell() {
		return nil
	}
	for _, command := range hostboot.Management {
		if string(name) != command {
			continue
		}
		if (command == "mola" || command == "timmy") && !bundledGuest(name) {
			return nil
		}
		n := uint64(load32(bootToolSize))
		if n != 0 && n <= bootInfo-toolBase {
			return physicalMemory(kernelPhysical(toolBase), n)
		}
		return nil
	}
	for _, a := range hostboot.Applets {
		if string(name) == a {
			return programs[2]
		}
	}
	for i := 1; i < len(hostboot.Names); i++ {
		if string(name) == hostboot.Names[i] {
			return programs[i]
		}
	}
	return nil
}

func hostBinary(path []byte) []byte {
	if len(path) > 5 && string(path[:5]) == "/bin/" {
		return hostProgram(path[5:])
	}
	return nil
}
