// Package health has what the kernel makes of the power button and the sensors
// of a Raspberry Pi: which press counts, how fast the fan turns and which
// warnings are news. All that a wrong value can do is set the wrong speed.
package health

const (
	settled = 50   // ms after which a contact does not bounce any more
	quiet   = 3000 // ms without a press before the first one counts
)

// Button turns looks at a contact into presses. Whoever switches the machine
// on may still hold the button, or press it again out of impatience, so the
// first press counts after a while without one.
type Button struct {
	since                     uint64 // when the contact changed
	started, raw, down, armed bool
}

// Look returns true once for each press, when it ends. A button that is stuck
// therefore does nothing, and nobody holds it when the machine is off.
func (b *Button) Look(down bool, ms uint64) bool {
	if !b.started || down != b.raw {
		b.started, b.raw, b.since = true, down, ms
		return false
	}
	if ms-b.since < settled {
		return false
	}
	pressed := b.down && !down && b.armed
	b.down = down
	if !down && ms-b.since >= quiet {
		b.armed = true
	}
	return pressed
}

// Temperature converts the sensor's register to thousandths of a degree
// Celsius. It is not good if the sensor says so or nobody can believe it.
func Temperature(register uint32, zero, slope int) (milli int, good bool) {
	milli = zero - slope*int(register&0x3ff)
	return milli, register&(1<<16|1<<10) != 0 && milli > -40000 && milli < 125000
}

// FullSpeed is the most that Fan returns.
const FullSpeed = 255

// Fan has the steps from the device tree of the Raspberry Pi 5.
type Fan struct{ step int }

// Next returns the speed for a temperature.
func (f *Fan) Next(milli int, good bool) int {
	steps := [...]struct{ from, speed int }{{50000, 75}, {60000, 125}, {67500, 175}, {75000, 250}}
	const hysteresis = 5000
	if !good {
		f.step = len(steps)
		return FullSpeed
	}
	for f.step < len(steps) && milli >= steps[f.step].from {
		f.step++
	}
	for f.step > 0 && milli < steps[f.step-1].from-hysteresis {
		f.step--
	}
	if f.step == 0 {
		return 0
	}
	return steps[f.step-1].speed
}

// Warnings, as numbers of bits in a set.
const (
	Voltage = iota
	Heat
	Warnings
)

// Watch keeps what the firmware has said about the power supply and the CPU.
type Watch struct {
	Now  uint32           // the warnings of the last answer
	Slow bool             // the firmware holds the CPU back, for whatever reason
	Seen uint32           // the warnings since the start
	Last [Warnings]uint64 // when, in ms
}

// Take reads an answer to the tag GET_THROTTLED: the low bits are about this
// moment and the high ones about the time since the last question. It returns
// the warnings that are news. One that comes and goes is news only once, until
// it stays away for ten minutes.
func (w *Watch) Take(flags uint32, milli int, good bool, ms uint64) (news uint32) {
	const again = 10 * 60 * 1000
	flags |= flags >> 16
	w.Now, w.Slow = 0, flags&(1<<1|1<<2|1<<3) != 0
	if flags&1 != 0 {
		w.Now |= 1 << Voltage
	}
	// The firmware also slows a cold CPU down, to spare a weak power supply.
	// It does so for the heat from 80 degrees on.
	if w.Slow && (good && milli >= 75000 || !good && w.Now == 0) {
		w.Now |= 1 << Heat
	}
	for i := range w.Last {
		if w.Now>>i&1 == 0 {
			continue
		}
		if w.Seen>>i&1 == 0 || ms-w.Last[i] >= again {
			news |= 1 << i
		}
		w.Last[i] = ms
	}
	w.Seen |= w.Now
	return news
}

// Text says what is wrong and what to do about it.
func Text(warning, board int) (problem, advice string) {
	switch {
	case warning == Heat:
		return "too hot, so the CPU is slower", "use a cooler and leave room for air"
	case board == 5:
		return "too little voltage", "use the official power supply with 27 W"
	}
	return "too little voltage", "use the official power supply with 15 W"
}
