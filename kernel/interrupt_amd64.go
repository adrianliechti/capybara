//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/checksum"
)

// Vectors after the CPU's exceptions, in the order of the irq* bits. The
// trap stubs in user_amd64.s set a bit in irqs for each.
const (
	timerVector    = 32
	serialVector   = 33
	networkVector  = 34
	kickVector     = 35
	spuriousVector = 47

	lapic        = directMap + 0xfee00000
	lapicEOI     = lapic + 0xb0
	lapicICR     = lapic + 0x300
	lapicTimer   = lapic + 0x320
	lapicInitial = lapic + 0x380
	lapicCurrent = lapic + 0x390
	lapicDivide  = lapic + 0x3e0
	ioapic       = directMap + 0xfec00000 // ISA lines
	ioapicVirtIO = directMap + 0xfec10000 // one line for each VirtIO MMIO slot
)

// The local APIC timer compares the TSC itself where the CPU can, and else
// counts down lapicTicks of its own clock in 2^32 TSC ticks.
var (
	tscDeadline bool
	lapicTicks  uint64
)

func hasTSCDeadline() bool
func writeTSCDeadline(deadline uint64)

// Every CPU has a TSS. The CPU enters the interrupt stack at RSP0 for a ring
// 3 exception. SYSCALL uses the same stack. Offsets are in user_amd64.s.
type archCPU struct {
	userSP uint64
	tss    [104]byte
	gdt    [7]uint64
	virt   x86Virtualization

	hidesCPUID bool // see hideCPUID
	addressSpace
}

var _ [8]byte = [unsafe.Offsetof(archCPU{}.tss)]byte{}

var (
	idt   [256][2]uint64
	tscHz uint64 = 3e9 // until calibrate measures it
)

func setKernelGS(base uintptr)
func pause()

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

func initCPUTables() {
	c := thisCPU()
	gdt, tss := &c.gdt, &c.tss
	gdt[1], gdt[2] = 0x00af9b000000ffff, 0x00cf93000000ffff
	gdt[3], gdt[4] = 0x00cff3000000ffff, 0x00affb000000ffff
	// An I/O bitmap beyond the TSS limit forbids user port I/O.
	tss[102] = byte(len(tss))
	base := uint64(uintptr(unsafe.Pointer(&tss[0])))
	gdt[5] = uint64(len(tss)-1) | (base&0xffffff)<<16 | 0x89<<40 | (base&0xff000000)<<32
	gdt[6] = base >> 32
	gdtr := tablePointer(uintptr(unsafe.Pointer(&gdt[0])), int(unsafe.Sizeof(*gdt)))
	idtr := tablePointer(uintptr(unsafe.Pointer(&idt[0])), int(unsafe.Sizeof(idt)))
	loadTables(&gdtr, &idtr)
	setKernelGS(uintptr(unsafe.Pointer(c)))
	setSyscall()
	initSpaces()
	if _, _, _, features := x86CPUID(0x80000001, 0); features>>27&1 != 0 {
		writeMSR(0xc0000103, 0) // what RDTSCP has for the number of the CPU
	}
	initX86KVM(c)
	features := initXState()
	if c.index == 0 {
		initShadow()
		checksum.Configure(useAVX, features&(1<<1) != 0) // AVX and PCLMULQDQ
	}
	// Enable the local APIC, which the reset ROM leaves off.
	store32(lapic+0xf0, 0x100|spuriousVector)
	store32(lapic+0x350, 1<<16)
}

// plainAPIC takes a CPU's APIC out of x2APIC mode, in which some firmware leaves
// it and where it has no registers in memory. INIT does not end that mode, so
// every CPU does it. The way back leads through an APIC that is off.
func plainAPIC() bool {
	const base, on, extended = 0x1b, 1 << 11, 1 << 10
	value := readMSR(base)
	if value&extended != 0 {
		writeMSR(base, value&^(on|extended))
		writeMSR(base, value&^extended|on)
		value = readMSR(base)
	}
	return value&extended == 0
}

func initCPUTimer() {
	store32(lapicDivide, 11)
	if tscDeadline {
		store32(lapicTimer, 2<<17|timerVector)
	} else {
		store32(lapicTimer, timerVector)
	}
}

func initSecondary(int) {
	if onPC() {
		plainAPIC()
		setMemoryTypes()
	}
	initCPUTables()
	initCPUTimer()
}

// nextCPU is the physical address of the state of the CPU that starts now.
// _start finds zero there on CPU 0.
var nextCPU uintptr

// startCPU has another CPU begin at the reset ROM or at a PC's trampoline,
// whose page is the vector.
func startCPU(i int, state uintptr) bool {
	nextCPU = state
	barrier()
	sendIPI(i, 0x4500) // INIT
	delay(10000)
	for range 2 {
		sendIPI(i, 0x4600|startPage())
		delay(200)
	}
	return true
}

const romPage = 0xf0 // of kernel/amd64/reset.S

func startPage() uint32 {
	if onPC() {
		return load32(bootTrampoline) >> 12
	}
	return romPage
}

func wantedCPUs() int {
	if onPC() {
		return acpi.cpus
	}
	return int(load32(bootCPUs))
}

func apicID(cpu int) uint32 {
	if onPC() {
		return acpi.apicIDs[cpu&(maxCPUs-1)]
	}
	return uint32(cpu)
}

func delay(us uint64) {
	for start := counter(); counter()-start < us*(tscHz/1e6); {
	}
}

func sendIPI(cpu int, command uint32) {
	store32(lapicICR+16, apicID(cpu)<<24)
	store32(lapicICR, command)
	for load32(lapicICR)&(1<<12) != 0 {
	}
}

func sendKick(cpu int) { sendIPI(cpu, 0x4000|kickVector) }

func initInterrupts() {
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
	initCPUTables()

	// The I/O APICs deliver the serial port and the network, so mask the
	// legacy PIC.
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
	// Measure the TSC and the APIC timer against the PIT, including on
	// hosts whose TSC frequency differs from QEMU's software CPU.
	store32(lapicDivide, 11)
	store32(lapicTimer, 1<<16)
	store32(lapicInitial, 0xffffffff)
	elapsed := calibrate()
	lapicTicks = max(1, uint64(0xffffffff-load32(lapicCurrent))<<32/elapsed)
	store32(lapicInitial, 0)
	tscDeadline = hasTSCDeadline()
	initCPUTimer()
	routeIRQ(ioapic, 4, serialVector) // COM1
	outb(serial+1, 1)                 // received data
}

// routeIRQ delivers the rising edge of an I/O APIC pin to this CPU.
func routeIRQ(base uintptr, pin, vector uint32) {
	store32(base, 0x11+2*pin)
	store32(base+16, 0)
	store32(base, 0x10+2*pin)
	store32(base+16, vector)
}

// calibrateMax is more than a second. A timer that stands still ends the wait.
const calibrateMax = 1 << 33

// calibrate sets tscHz and returns the ticks of the TSC that this took.
func calibrate() uint64 {
	if onPC() && acpi.timer != 0 {
		// Recent PCs may have no PIT, but this timer, of at least 24 bits.
		first, start := inl(acpi.timer), counter()
		var ticks uint32
		for ticks < 35795 && counter()-start < calibrateMax {
			ticks = (inl(acpi.timer) - first) & 0xffffff
		}
		if elapsed := counter() - start; ticks >= 35795 {
			tscHz = elapsed * 3579545 / uint64(ticks)
			return elapsed
		}
	}
	setPIT(65535)
	start := counter()
	first := pitCount()
	var ticks uint16
	for ticks < 11932 {
		if counter()-start > calibrateMax {
			panicText("the machine has no timer that works")
		}
		ticks = first - pitCount()
	}
	elapsed := counter() - start
	tscHz = elapsed * 1193182 / uint64(ticks)
	return elapsed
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

// finishIRQ completes the interrupt that ended a user program's slice. The
// trap stub recorded it, but has no mapping of the APIC in a guest's root.
func finishIRQ() {
	store32(lapicEOI, 0)
	timerFired()
}

func timerFired() {
	if c := thisCPU(); c.irqs&irqTimer != 0 {
		c.irqs &^= irqTimer
		c.timerAt = 0
	}
}

// idle sleeps until an interrupt. Its handler runs inside waitIRQ.
func idle() {
	c := thisCPU()
	c.asleep = true
	unlock()
	waitIRQ()
	lock()
	c.asleep = false
	timerFired()
}

func setTimer(deadline uint64) {
	if tscDeadline {
		writeTSCDeadline(deadline)
		return
	}
	var ticks uint64
	if deadline != 0 {
		// Never round a deadline down to zero, which stops the timer.
		now := counter()
		wait := max(deadline, now+1) - now
		ticks = min(min(wait, 1<<31)*lapicTicks>>32+1, 0xffffffff)
	}
	store32(lapicInitial, uint32(ticks))
}

func enableNetworkIRQ(base uintptr) {
	routeIRQ(ioapicVirtIO, uint32((base-virtioBase)/0x200), networkVector)
}
