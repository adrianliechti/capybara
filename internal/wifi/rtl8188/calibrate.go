package rtl8188

// What the calibration changes and puts back.
var (
	converters  = [...]uint16{0x85c, 0xe6c, 0xe70, 0xe74, 0xe78, 0xe7c, 0xe80, 0xe84, 0xe88, 0xe8c, 0xed0, 0xed4, 0xed8, 0xedc, 0xee0, 0xeec}
	modemStates = [...]uint16{0xc04, 0xc08, 0x870, 0x874, 0x860, 0x864, 0xb68, 0xb6c, 0xa04}
)

type balance struct {
	send, receive   [2]uint32
	sends, receives bool
}

func near(a, b [2]uint32) bool {
	for i := range a {
		if a[i]-b[i]+5 > 10 {
			return false
		}
	}
	return true
}

// calibrate evens out the two halves of the signal. The radio sends to itself
// until two results agree. Without that it works too, just not as well.
func (d *Driver) calibrate() {
	var kept [len(converters)]uint32
	var states [len(modemStates)]uint32
	for i, r := range converters {
		kept[i] = d.read32(r)
	}
	pause, beacon, beacon1, pin := d.read8(sendPause), d.read8(beaconControl), d.read8(beaconControl+1), d.read32(pins)
	for i, r := range modemStates {
		states[i] = d.read32(r)
	}
	gains := [2]uint32{d.read32(gainA) & 0xff, d.read32(gainB) & 0xff}
	serial := d.read32(serialA)

	var last balance
	for try := range 3 {
		now := d.measure(beacon, beacon1, pin)

		if serial&0x100 == 0 {
			d.write32(serialA, serial)
			d.write32(serialB, serial)
		}
		for i, r := range converters {
			d.write32(r, kept[i])
		}
		d.write8(sendPause, pause)
		d.write8(beaconControl, beacon)
		d.write8(beaconControl+1, beacon1)
		d.write32(pins, pin)
		for i, r := range modemStates {
			d.write32(r, states[i])
		}
		for i, r := range [...]uint16{gainA, gainB} {
			d.change(r, 4, 0xff, 0x50)
			d.change(r, 4, 0xff, gains[i])
		}
		d.write32(0xe30, 0x01008c00)
		d.write32(0xe34, 0x01008c00)

		if try > 0 && now.sends && last.sends && near(now.send, last.send) {
			d.balanceSend(now.send)
			if now.receives && last.receives && near(now.receive, last.receive) {
				d.balanceReceive(now.receive)
			}
			return
		}
		last = now
	}
}

func (d *Driver) measure(beacon, beacon1, pin uint32) (b balance) {
	for i, r := range converters {
		v := uint32(0x0bdb25a0)
		if i == 0 {
			v = 0x0b1b25a0
		}
		d.write32(r, v)
	}
	d.change(serialA, 4, 0, 0x100)
	d.change(serialB, 4, 0, 0x100)
	d.write32(0xc04, 0x03a05600)
	d.write32(0xc08, 0x000800e4)
	d.write32(0x874, 0x22204000)
	d.write8(sendPause, 0x3f)
	d.write8(beaconControl, beacon&^8)
	d.write8(beaconControl+1, beacon1&^8)
	d.write8(pins, pin&^0x20)
	d.write32(0xb68, 0x00080000)
	d.write32(0xe28, 0x80800000)
	d.write32(0xe40, 0x01007c00)
	d.write32(0xe44, 0x01004800)
	for range 2 {
		d.write32(0xe30, 0x10008c1f)
		d.write32(0xe34, 0x10008c1f)
		d.write32(0xe38, 0x82140102)
		d.write32(0xe3c, 0x28160502)
		d.write32(0xe4c, 0x001028d1)
		d.write32(0xe48, 0xf9000000)
		d.write32(0xe48, 0xf8000000)
		d.bus.Wait(1000)

		b = balance{}
		status := d.read32(0xeac)
		b.send = [2]uint32{d.read32(0xe94) >> 16 & 0x3ff, d.read32(0xe9c) >> 16 & 0x3ff}
		if status&(1<<28) != 0 || b.send[0] == 0x142 || b.send[1] == 0x042 {
			continue
		}
		b.sends = true
		b.receive = [2]uint32{d.read32(0xea4) >> 16 & 0x3ff, status >> 16 & 0x3ff}
		b.receives = status&(1<<27) == 0 && b.receive[0] != 0x132 && b.receive[1] != 0x036
	}
	d.write32(0xe28, 0)
	d.write32(radioWrite, 0x00032ed3)
	return b
}

func signed10(v uint32) int32 { return int32(v<<22) >> 22 }

func (d *Driver) balanceSend(v [2]uint32) {
	whole := int32(d.read32(0xc80) >> 22)
	x, y := signed10(v[0])*whole, signed10(v[1])*whole
	d.change(0xc80, 4, 0x3ff, uint32(x>>8)&0x3ff)
	d.change(0xc4c, 4, 1<<31, uint32(x>>7)&1<<31)
	d.change(0xc94, 4, 0xf0000000, uint32(y>>8)&0x3c0<<22)
	d.change(0xc80, 4, 0x003f0000, uint32(y>>8)&0x3f<<16)
	d.change(0xc4c, 4, 1<<29, uint32(y>>7)&1<<29)
}

func (d *Driver) balanceReceive(v [2]uint32) {
	d.change(0xc14, 4, 0xffff, v[0]|v[1]&0x3f<<10)
	d.change(0xca0, 4, 0xf0000000, v[1]&0x3c0<<22)
}

func (d *Driver) calibrateOscillator() {
	const always = 0x70
	mode := d.read8(longSymbols + 3)
	var radio uint32
	if mode&always != 0 {
		d.write8(longSymbols+3, mode&^always)
		radio = d.readRadio(radioMode)
		d.writeRadio(radioMode, radio&^0x70000|1<<16)
	} else {
		d.write8(sendPause, 0xff)
	}
	d.writeRadio(radioChannel, d.readRadio(radioChannel)|0x8000)
	d.bus.Wait(100000)
	if mode&always != 0 {
		d.write8(longSymbols+3, mode)
		d.writeRadio(radioMode, radio)
	} else {
		d.write8(sendPause, 0)
	}
}
