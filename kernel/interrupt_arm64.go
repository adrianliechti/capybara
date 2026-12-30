//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/checksum"

// QEMU virt uses a GICv2 CPU interface with the portable machine and a
// GICv3 redistributor and system registers with Apple's Hypervisor.framework.
const kickSGI = 0

// A Raspberry Pi has its GICv2 elsewhere.
var (
	gic       uintptr = deviceMap + 0x08000000
	gicCPU    uintptr = deviceMap + 0x08010000
	gicR      uintptr = deviceMap + 0x080a0000 // redistributors
	serialSPI uint32  = 33                     // PL011
)

func initGICv3CPU()
func ackGICv3() uint32
func endGICv3(id uint32)

var gicv3 bool // set before other CPUs start
var hasEL2 uint32

func initInterrupts() {
	if hasEL2 != 0 {
		printText("Capybara EL2\n")
	}
	gicv3 = load32(bootGICVersion) == 3 || onPC() && acpi.redistributors
	if gicv3 {
		wakeRedistributor(0)
		store32(gic+0x84, 0xffffffff) // group 1 SPIs 32..63
		store32(gic+0x88, 0xffffffff) // group 1 SPIs 64..95
		store32(gic, 0x13)            // affinity routing, groups 0 and 1
	} else {
		store32(gic, 1)
	}
	initCPUInterrupts(0)
	enableSPI(uintptr(serialSPI))
}

// Each CPU has a redistributor with the state of its private interrupts.
func redistributor(cpu int) uintptr { return gicR + uintptr(cpu)*0x20000 }

func wakeRedistributor(cpu int) {
	r := redistributor(cpu)
	store32(r+0x14, load32(r+0x14)&^2) // GICR_WAKER.ProcessorSleep
	for load32(r+0x14)&4 != 0 {
	}
	store32(r+0x10080, 0xffffffff) // group 1 PPIs and SGIs
}

func initCPUInterrupts(cpu int) {
	caps, _ := hwcap()
	thisCPU().hasLSE = caps&(1<<8) != 0
	if cpu == 0 {
		checksum.Configure(true, caps&(1<<4) != 0) // PMULL
	}
	base := gic
	if gicv3 {
		base = redistributor(cpu) + 0x10000
		initGICv3CPU()
	} else {
		store32(gicCPU+4, 0xff)
		store32(gicCPU, 1)
	}
	// The virtual timer's private interrupt, and the one for kick.
	store32(base+0x400, 0x80808080)
	store32(base+0x418, 0x80808080)
	store32(base+0x100, 1<<27|1<<kickSGI)
	if hasEL2 != 0 {
		store32(base+0x100, 1<<26|1<<30)
	}
}

type archCPU struct {
	hasLSE bool // first field, see swap32 in boot_arm64.s
}

func callFirmware(function, a, b, c uintptr) int64
func secondaryStart() uintptr
func sendSGI(value uint64)
func pause()

// startCPU has the firmware (PSCI) start a CPU with its state in x0.
func startCPU(i int, state uintptr) bool {
	if onPi() {
		return startPiCPU(i, state)
	}
	const cpuOn = 0xc4000003
	return callFirmware(cpuOn, uintptr(i), secondaryStart()+kernelOffset, state) == 0
}

func initSecondary(cpu int) {
	if gicv3 {
		wakeRedistributor(cpu)
	}
	initCPUInterrupts(cpu)
}

func sendKick(cpu int) {
	if gicv3 {
		sendSGI(kickSGI<<24 | 1<<uint(cpu&15))
	} else {
		barrier()
		store32(gic+0xf00, 1<<(16+uint(cpu&15))|kickSGI)
	}
}

func enableSPI(id uintptr) {
	if gicv3 {
		// Devices interrupt CPU 0.
		store32(gic+0x6000+8*id, 0)
		store32(gic+0x6000+8*id+4, 0)
	} else {
		store32(gic+0x800+(id&^3), 0x01010101)
	}
	store32(gic+0x400+(id&^3), 0x80808080)
	store32(gic+0x100+4*(id/32), 1<<(id%32))
}

// networkSPI is the interrupt of the NIC.
var networkSPI uint32

// finishIRQ completes the interrupt that ended a user program's slice or
// woke an idle CPU. Disarming the timer lowers its line, so a tick needs no
// access to the interrupt controller, which can be an exit to the VMM. An
// interrupt that came with it is still pending at the next entry.
func finishIRQ() {
	c := thisCPU()
	if c.timerAt != 0 && counter() >= c.timerAt {
		disarmTimer()
		return
	}
	var id uint32
	if gicv3 {
		if id = ackGICv3(); id < 1020 {
			endGICv3(id)
		}
	} else {
		ack := load32(gicCPU + 12)
		if id = ack & 1023; id < 1020 {
			store32(gicCPU+16, ack)
		}
	}
	switch id {
	case kickSGI:
		c.irqs |= irqKick
	case serialSPI:
		c.irqs |= irqSerial
	case networkSPI:
		c.irqs |= irqNetwork
	}
}

// idle sleeps until an interrupt. They stay masked at EL1, so WFI returns
// without an exception and leaves the interrupt pending.
func idle() {
	c := thisCPU()
	c.asleep = true
	unlock()
	waitIRQ()
	lock()
	c.asleep = false
	finishIRQ()
}
