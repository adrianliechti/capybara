//go:build baremetal

package main

// QEMU virt uses a GICv2 CPU interface with the portable machine and a
// GICv3 redistributor and system registers with Apple's Hypervisor.framework.
const (
	gic    = deviceMap + 0x08000000
	gicCPU = gic + 0x10000
	gicR   = gic + 0xa0000 // CPU 0 redistributor
	gicSGI = gicR + 0x10000

	serialSPI = 33 // PL011
)

func initGICv3CPU()
func ackGICv3() uint32
func endGICv3(id uint32)

var gicv3 bool

func initInterrupts() {
	gicv3 = load32(bootGICVersion) == 3
	if gicv3 {
		store32(gicR+0x14, load32(gicR+0x14)&^2) // GICR_WAKER.ProcessorSleep
		for load32(gicR+0x14)&4 != 0 {
		}
		store32(gicSGI+0x80, 0xffffffff) // group 1 PPIs
		store32(gic+0x84, 0xffffffff)    // group 1 SPIs 32..63
		store32(gic+0x88, 0xffffffff)    // group 1 SPIs 64..95
		store32(gic, 0x13)               // affinity routing, groups 0 and 1
		initGICv3CPU()
	} else {
		store32(gic, 1)
		store32(gicCPU+4, 0xff)
		store32(gicCPU, 1)
	}
	enableSPI(serialSPI)
	enableTimerIRQ()
}

func enableSPI(id uintptr) {
	if gicv3 {
		// CPU 0 has affinity 0 on the single-CPU virt machine.
		store32(gic+0x6000+8*id, 0)
		store32(gic+0x6000+8*id+4, 0)
	} else {
		store32(gic+0x800+(id&^3), 0x01010101)
	}
	store32(gic+0x400+(id&^3), 0x80808080)
	store32(gic+0x100+4*(id/32), 1<<(id%32))
}

// enableTimerIRQ lets the virtual timer's private interrupt through.
func enableTimerIRQ() {
	base := uintptr(gic)
	if gicv3 {
		base = gicSGI
	}
	store32(base+0x418, 0x80808080)
	store32(base+0x100, 1<<27)
}

// networkSPI is the interrupt of the VirtIO slot that has the NIC.
var networkSPI uint32

// finishIRQ completes the interrupt that ended a user program's slice or
// woke an idle CPU. Disarming the timer lowers its line, so a tick needs no
// access to the interrupt controller, which can be an exit to the VMM. An
// interrupt that came with it is still pending at the next entry.
func finishIRQ() {
	if timerAt != 0 && counter() >= timerAt {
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
	case serialSPI:
		irqs |= irqSerial
	case networkSPI:
		irqs |= irqNetwork
	}
}

// idle sleeps until an interrupt. They stay masked at EL1, so WFI returns
// without an exception and leaves the interrupt pending.
func idle() {
	waitIRQ()
	finishIRQ()
}
