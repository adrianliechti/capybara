//go:build baremetal

package main

// The PL011, for the queue in serial.go.
func serialFull() bool   { return load32(uart+0x18)&(1<<5) != 0 }
func serialIdle() bool   { return load32(uart+0x18)&(1<<3) == 0 }
func serialSend(ch byte) { store32(uart, uint32(ch)) }

// serialNotify asks for the interrupt that says there is room.
func serialNotify(on bool) {
	mask := uint32(1<<4 | 1<<6)
	if on {
		mask |= 1 << 5
	}
	store32(uart+0x38, mask)
}

func queuesSerial() bool { return onPi() || onPC() }

// pollDevices serves what has no interrupt here, on CPU 0. It may bring the
// scheduler's next look forward.
func pollDevices(now uint64, deadline *uint64) {
	if onPC() {
		sendSerial()
		pollPCI(now, deadline)
	}
	if !onPi() {
		pollVirtIO(now, deadline)
		updateScreen(now, deadline)
		return
	}
	second := frequency()
	sendSerial()
	if load32(uart+0x18)&(1<<4) == 0 {
		thisCPU().irqs |= irqSerial // should a board have another interrupt for it
	}
	card.watch()
	superviseButton()
	pollFirmware(now)
	if usbReady {
		pollUSB(now)
		*deadline = min(*deadline, now+second/125)
		pollWifi(now, deadline)
	}
	updateScreen(now, deadline)
	if board == pi5 && link != nil {
		// Look often while frames arrive, which fills at most a tenth of
		// the ring, and rarely otherwise.
		pause := second / 1000
		if now-pi5NIC.last < second/50 {
			pause = second / 10000
		}
		*deadline = min(*deadline, now+pause)
	}
	setLight(now/second&1 == 0)
}
