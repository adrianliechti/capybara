//go:build baremetal

package main

// The keyboard controller of a PC (8042). Hosts of virtual machines often have
// their console's keyboard there, and none on USB.
const (
	ps2Data   = 0x60
	ps2Status = 0x64 // and commands

	ps2Full  = 1 << 0 // there is something to read
	ps2Busy  = 1 << 1 // it has not taken what was written
	ps2Mouse = 1 << 5 // what there is to read is from the other connector
)

func ps2Wait(mask, want byte) bool {
	for start := counter(); inb(ps2Status)&mask != want; pause() {
		if counter()-start > frequency()/20 {
			return false
		}
	}
	return true
}

func ps2Write(port uint16, value byte) bool {
	if !ps2Wait(ps2Busy, 0) {
		return false
	}
	outb(port, value)
	return true
}

func ps2Drain() {
	for range 64 {
		if inb(ps2Status)&ps2Full == 0 {
			return
		}
		inb(ps2Data)
	}
}

// startPS2 follows the start of USB, for whose keyboards the firmware can
// pretend that they are here.
func startPS2() {
	if inb(ps2Status) == 0xff {
		return // no controller
	}
	if !ps2Write(ps2Status, 0xad) || !ps2Write(ps2Status, 0xa7) { // nobody sends
		return
	}
	ps2Drain()
	if !ps2Write(ps2Status, 0x20) || !ps2Wait(ps2Full, ps2Full) {
		return
	}
	// Translate the codes, with a clock for the keyboard and no interrupts.
	setup := inb(ps2Data)&^(1<<0|1<<1|1<<4) | 1<<6 | 1<<5
	if !ps2Write(ps2Status, 0x60) || !ps2Write(ps2Data, setup) || !ps2Write(ps2Status, 0xae) {
		return
	}
	// Only a keyboard answers when it is told to send its keys.
	if !ps2Write(ps2Data, 0xf4) {
		return
	}
	for range 8 {
		if !ps2Wait(ps2Full, ps2Full) {
			return
		}
		if inb(ps2Data) == 0xfa {
			devices.PS2.Found = true
			return
		}
	}
}

// pollPS2 needs the kernel's lock.
func pollPS2() {
	if !devices.PS2.Found {
		return
	}
	now := uint32(milliseconds())
	for range 16 { // as much as the controller keeps
		status := inb(ps2Status)
		if status&ps2Full == 0 {
			break
		}
		if code := inb(ps2Data); status&ps2Mouse == 0 {
			functionKey(devices.PS2.Code(code, now, route))
		}
	}
	devices.PS2.Repeat(now, route)
}
