//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/shell"

const noSensor = "This machine has no sensor that Capybara can read.\n"

// The button that switches the machine off. Where it is depends on the machine,
// see pollButton.
var (
	pressed    bool
	buttonNext uint64 // when to look again
)

// watchButton notes a press, also during a long job of CPU 0, after which
// superviseButton gets to it. One during the start does not count.
func watchButton() {
	if !greeted {
		return
	}
	if now := milliseconds(); now >= buttonNext {
		buttonNext = now + 10
		if pollButton(now) {
			pressed = true
		}
	}
}

// superviseButton does what the command poweroff does.
func superviseButton() {
	watchButton()
	if pressed {
		printText("\nPower button.\n")
		powerAction(shell.PowerOff)
	}
}
