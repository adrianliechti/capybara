//go:build baremetal

package main

import "unsafe"

// One TSS for the single virtual CPU. The CPU enters the interrupt
// stack at RSP0 for a ring 3 exception. SYSCALL uses the same stack.
var (
	gdt   [7]uint64
	idt   [256][2]uint64
	tss   [104]byte
	tscHz uint64
)

//go:noescape
func loadTables(gdtr, idtr *[10]byte)

//go:noescape
func handlers(vectors *[256]uintptr)
func setSyscall()

func tablePointer(addr uintptr, size int) (d [10]byte) {
	*(*uint16)(unsafe.Pointer(&d[0])) = uint16(size - 1)
	*(*uintptr)(unsafe.Pointer(&d[2])) = addr
	return
}

func initInterrupts() {
	gdt[1], gdt[2] = 0x00af9b000000ffff, 0x00cf93000000ffff
	gdt[3], gdt[4] = 0x00cff3000000ffff, 0x00affb000000ffff
	// An I/O bitmap beyond the TSS limit forbids user port I/O.
	tss[102] = byte(len(tss))
	base := uint64(uintptr(unsafe.Pointer(&tss[0])))
	gdt[5] = uint64(len(tss)-1) | (base&0xffffff)<<16 | 0x89<<40 | (base&0xff000000)<<32
	gdt[6] = base >> 32
	var vectors [256]uintptr
	handlers(&vectors)
	for i, ptr := range vectors {
		if ptr == 0 {
			continue
		}
		addr := uint64(ptr)
		// All gates have DPL 0. In particular a user INT3 must fault
		// before it retires so Roomette can interpret it at its RIP
		// and deliver the Linux breakpoint event exactly once.
		idt[i] = [2]uint64{addr&0xffff | 8<<16 | 0x8e<<40 | (addr&0xffff0000)<<32, addr >> 32}
	}
	gdtr := tablePointer(uintptr(unsafe.Pointer(&gdt[0])), int(unsafe.Sizeof(gdt)))
	idtr := tablePointer(uintptr(unsafe.Pointer(&idt[0])), int(unsafe.Sizeof(idt)))
	loadTables(&gdtr, &idtr)
	setSyscall()
	initXState()

	// The reset ROM leaves the local APIC masked. Route PIC output
	// through LINT0 in virtual-wire mode and enable the local APIC.
	store32(0xfee000f0, 0x1ff)
	store32(0xfee00350, 7<<8)

	// Remap the legacy PIC away from the CPU exceptions. IRQ0 is the
	// PIT. Service the serial port and VirtIO queues at each tick.
	outb(0x20, 0x11)
	outb(0xa0, 0x11)
	outb(0x21, 32)
	outb(0xa1, 40)
	outb(0x21, 4)
	outb(0xa1, 2)
	outb(0x21, 1)
	outb(0xa1, 1)
	outb(0x21, 0xff)
	outb(0xa1, 0xff)
	// Measure the TSC against the PIT, including on hosts whose TSC
	// frequency differs from QEMU's software CPU.
	setPIT(65535)
	start := counter()
	first := pitCount()
	var ticks uint16
	for ticks < 11932 {
		ticks = first - pitCount()
	}
	tscHz = (counter() - start) * 1193182 / uint64(ticks)
	setPIT(1193)
	outb(0x21, 0xfe)
}

func setPIT(divisor uint16) {
	outb(0x43, 0x34)
	outb(0x40, byte(divisor))
	outb(0x40, byte(divisor>>8))
}
func pitCount() uint16 {
	outb(0x43, 0)
	return uint16(inb(0x40)) | uint16(inb(0x40))<<8
}
func frequency() uint64 { return tscHz }
func finishIRQ()        { outb(0x20, 0x20) }

// The periodic 1 ms tick covers every deadline, including shell idle.
func armTimer(deadline uint64)      {}
func timerIRQ(enable bool)          {}
func enableNetworkIRQ(base uintptr) {}
