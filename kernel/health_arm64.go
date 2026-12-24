//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/health"

// What a Raspberry Pi has around its power supply: the button and the fan of a
// Pi 5, the temperature, and the firmware's opinion on the voltage.

const (
	// The Pi 5's button connects pin 20 of this bank to ground.
	buttonPins = directMap + 0x107d508500
	buttonPin  = 20

	// RP1's PWM1 has the fan on its last channel. The device tree wants 41566
	// ns, here in cycles of 50 MHz.
	fanPWM     = 0x9c000
	fanChannel = 3
	fanPeriod  = 2078
)

var (
	button health.Button

	fan struct {
		base    uintptr // of RP1's PWM1, or zero
		started uint64
		steps   health.Fan
		speed   int
		found   bool // it has turned
	}

	watch       health.Watch
	watchNext   uint64
	watchErrors int
	watched     bool // the firmware has answered
)

func initHealth() {
	if board != pi5 {
		return
	}
	initButton()
	if base, _ := rp1Windows(); base != 0 {
		startFan(base)
	}
}

// initButton makes the pin an input with a resistor to 3.3 V. The chip's later
// stepping has the same pins, but other registers for their use.
func initButton() {
	const registers = directMap + 0x107d504100
	function, pull, shift := uintptr(registers+0x08), uintptr(registers+0x20), 24
	if laterChip {
		function, pull, shift = registers+0x04, registers+0x14, 4
	}
	store32(buttonPins+8, load32(buttonPins+8)|1<<buttonPin)
	store32(function, load32(function)&^(15<<16))
	store32(pull, load32(pull)&^(3<<shift)|2<<shift)
}

func pollButton(ms uint64) bool {
	return board == pi5 && button.Look(load32(buttonPins+4)>>buttonPin&1 == 0, ms)
}

// startFan has the fan turn as fast as it can. The firmware may have left it
// off. While the pin is low, or nobody drives it, the fan has full speed.
func startFan(base uintptr) {
	const enable = 1 << 11
	clock := base + 0x18084
	write(clock, read(clock)&^enable)
	barrier()
	delayUS(10)
	write(clock+4, 1) // divisor
	write(clock+8, 0)
	control := read(clock)&^0x3e0 | 2<<5 // the crystal
	write(clock, control)
	write(clock, control|enable)

	fan.base, fan.started = base+fanPWM, counter()
	write(fan.base+0x48, fanPeriod)
	write(fan.base+0x4c, 0)           // phase
	write(fan.base+0x44, 1<<8|1<<3|1) // low during the duty
	write(fan.base, 1<<fanChannel)
	setFan(health.FullSpeed)
	barrier()
	delayUS(100)

	const pin = 45 - 34 // in bank 2
	pad, function := base+0xf8004+pin*4, base+0xd8004+pin*8
	write(pad, read(pad)&^0x8c|0x44) // pull down
	write(function, read(function)&^0x3f01f)
	barrier()
}

// setFan is also for a kernel that crashes, so it only writes. Speed zero
// needs the channel on, or the pin goes low.
func setFan(speed int) {
	if fan.base == 0 {
		return
	}
	fan.speed = speed
	write(fan.base+0x50, uint32(speed*fanPeriod+health.FullSpeed-1)/health.FullSpeed)
	write(fan.base, 1<<fanChannel|1<<31)
	barrier()
}

// coolFull is for when nobody may be there to look at the temperature.
func coolFull() { setFan(health.FullSpeed) }

// cool sets the fan to the temperature. Whoever feeds the watchdog calls it:
// should the kernel hang, the machine starts again before it gets hot. So
// without a watchdog, the fan stays at full speed.
func cool() {
	if fan.base == 0 || dying != 0 {
		return
	}
	if fanRPM() != 0 {
		fan.found = true
	}
	if counter()-fan.started > 3*frequency() { // to see and hear whether it turns
		setFan(fan.steps.Next(temperature()))
	}
}

// fanRPM is what RP1's own firmware makes of the fan's signal.
func fanRPM() uint32 { return read(fan.base + 0x3c) }

// temperature reads the sensor in the CPU's chip, in thousandths of a degree.
func temperature() (milli int, good bool) {
	if board == pi4 {
		return health.Temperature(load32(directMap+0xfd5d2200), 410040, 487)
	}
	return health.Temperature(load32(directMap+0x107d542200), 450000, 550)
}

// pollFirmware asks every two seconds whether there was too little voltage or
// too much heat. The others can have the kernel until the answer is there.
func pollFirmware(now uint64) {
	if now < watchNext || watchErrors == 3 {
		return
	}
	watchNext = now + 2*frequency()
	flags := [1]uint32{0xffff} // forget what has been
	unlock()
	good := property(0x30046, flags[:])
	lock()
	if !good {
		if watchErrors++; watchErrors == 3 {
			watched, watch.Slow = false, false
		}
		return
	}
	watched, watchErrors = true, 0
	milli, known := temperature()
	news := watch.Take(flags[0], milli, known, milliseconds())
	for i := range health.Warnings {
		if news>>i&1 != 0 {
			problem, advice := health.Text(i, board)
			printText("\nWarning: ")
			printText(problem)
			printText(". Please ")
			printText(advice)
			printText(".\n")
		}
	}
	if news != 0 && greeted && attached == nil && foreground == nil {
		console.Redraw()
	}
}

func temperatureCommand() {
	if !onPi() {
		printText(noSensor)
		return
	}
	if milli, good := temperature(); !good {
		printText("The sensor has no temperature")
	} else {
		if milli < 0 {
			put('-')
			milli = -milli
		}
		printNumber(uint64(milli / 1000))
		put('.')
		printDigits(uint64(milli/100%10), 1)
		printText(" C")
	}
	if watch.Slow {
		printText(", the firmware slows the CPU down")
	}
	put('\n')
	describeFan()
	if !watched {
		printText("The firmware does not say whether the voltage is right.\n")
		return
	}
	for i := range health.Warnings {
		if watch.Seen>>i&1 == 0 {
			continue
		}
		problem, advice := health.Text(i, board)
		printText(problem)
		if watch.Now>>i&1 != 0 {
			printText(", now")
		} else {
			printText(", last ")
			printSpan((milliseconds() - watch.Last[i]) * 1e6)
			printText(" ago")
		}
		printText(": ")
		printText(advice)
		put('\n')
	}
	if watch.Seen == 0 {
		printText("no warnings since the start\n")
	}
}

func describeFan() {
	if board != pi5 {
		return
	}
	printText("fan ")
	if fan.base == 0 {
		printText("unknown, RP1 does not answer\n")
		return
	}
	if fan.speed == 0 {
		printText("off")
	} else {
		printNumber(uint64(fan.speed * 100 / health.FullSpeed))
		printText(" %")
	}
	switch rpm := fanRPM(); {
	case rpm != 0:
		printText(", ")
		printNumber(uint64(rpm))
		printText(" rpm")
	case !fan.found:
		printText(", none found")
	case fan.speed != 0:
		printText(", but it does not turn")
	}
	put('\n')
}
