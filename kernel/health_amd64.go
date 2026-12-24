//go:build baremetal

package main

func temperatureCommand() { printText(noSensor) }

// A PC's fan is not the kernel's business.
func cool()     {}
func coolFull() {}

const powerButton = 1 << 8 // in ACPI's PM1 registers

// initHealth has the chipset note when somebody presses the button. This only
// reaches the kernel while the firmware leaves the button to it, as in QEMU.
func initHealth() {
	if acpi.event != 0 {
		outw(acpi.eventOn, inw(acpi.eventOn)|powerButton)
	}
}

var buttonArmed uint64

// pollButton forgets presses until the shell has been there for a while, like
// the button of a Raspberry Pi.
func pollButton(ms uint64) bool {
	if buttonArmed == 0 {
		buttonArmed = ms + 3000
	}
	if acpi.event == 0 || inw(acpi.event)&powerButton == 0 {
		return false
	}
	outw(acpi.event, powerButton)
	return ms >= buttonArmed
}
