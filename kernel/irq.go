//go:build baremetal

package main

// Interrupts that arrived at a CPU (processor.irqs) and whose device was not serviced yet. Only the
// interrupt entry sets a bit, so the scheduler polls a device's registers
// once for each interrupt. On a virtual machine every such access is an
// exit to the VMM and costs more than a system call.
const (
	irqTimer   = 1 << 0
	irqSerial  = 1 << 1
	irqNetwork = 1 << 2
	irqKick    = 1 << 3 // from another CPU, see process.kick
)

// armTimer has the timer fire no later than deadline. An earlier one stays,
// because a short slice costs less than programming the timer for every
// guest entry. The scheduler computes its deadlines again on each tick.
func armTimer(deadline uint64) {
	c := thisCPU()
	if c.timerAt != 0 && c.timerAt <= deadline {
		return
	}
	c.timerAt = deadline
	setTimer(deadline)
}

// early says that the interrupt which finishIRQ completed was only a tick
// from before deadline, and arms the timer again. Nothing else is due.
func early(deadline uint64) bool {
	if thisCPU().irqs != 0 || counter() >= deadline {
		return false
	}
	armTimer(deadline)
	return true
}

func disarmTimer() {
	if c := thisCPU(); c.timerAt != 0 {
		c.timerAt = 0
		setTimer(0)
	}
}
