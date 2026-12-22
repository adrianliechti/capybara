//go:build baremetal && arm64 && qemuvirt

package main

// Test platform for the same xHCI code as RP1, using QEMU's PCIe host
// bridge and a PL011. No framebuffer or board firmware on this machine.
const (
	ramBase      = 0x40000000
	mailbox      = 0
	fixedDisplay = false
	uart         = 0x09000000
	uartHz       = 24000000
	timer        = 0
)

func boardName() string { return "QEMU virt  /  xHCI" }
func initPins()         {}
func light(bool)        {}

func initIO() {
	const config = 0x3f008000 // ECAM bus 0, slot 1
	const base = 0x10000000
	if read(config) != 0x000d1b36 {
		text("no PCI controller\n")
		return
	}
	write(config+0x10, base)
	write(config+0x14, 0)
	write(config+4, 6) // bus master, memory space
	barrier()
	if !controllers[0].init(base, xMemory, 0) {
		text("xHCI setup failed\n")
	}
}
