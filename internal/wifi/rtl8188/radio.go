package rtl8188

func (d *Driver) startModem() {
	d.change(sysEnable, 2, 0, 0x2003)
	d.write16(pll, 0xdb83)
	d.write8(radioControl, 7)
	d.write8(sysEnable, 0x17)
	d.write8(regulatorHCI, 0x0f)
	d.write8(0x15, 0xe9)
	d.write8(crystal+1, 0x80)
	for _, s := range basebandValues {
		d.write32(s.reg, s.value)
	}
	for _, v := range gainValues {
		d.write32(gainTable, v)
	}
	d.strongCCK = d.read32(serialReadA)&0x200 != 0
}

func (d *Driver) writeRadio(register uint16, v uint32) {
	d.write32(radioWrite, uint32(register&0x3f)<<20|v&0xfffff)
	d.bus.Wait(1)
}

func (d *Driver) readRadio(register uint16) uint32 {
	const edge = 1 << 31
	v := d.read32(serialReadA)
	d.write32(serialReadA, v&^edge)
	d.bus.Wait(1000)
	d.write32(serialReadA, v&^(0xff<<23)|uint32(register)<<23|edge)
	d.bus.Wait(1000)
	d.write32(serialReadA, v|edge)
	d.bus.Wait(1000)
	if d.read32(serialA)&0x100 != 0 {
		return d.read32(readParallel) & 0xfffff
	}
	return d.read32(readSerial) & 0xfffff
}

func (d *Driver) startRadio() {
	kind := d.read32(interfaceSet) & 0x10
	d.change(interfaceOut, 4, 0, 0x100000)
	d.bus.Wait(50)
	d.change(interfaceOut, 4, 0, 0x10)
	d.bus.Wait(50)
	d.change(serialReadA, 4, 0x400, 0)
	d.bus.Wait(50)
	d.change(serialReadA, 4, 0x800, 0)
	d.bus.Wait(50)
	for _, s := range radioValues {
		if s.reg == 0xfe {
			d.bus.Wait(50000)
			continue
		}
		d.writeRadio(s.reg, s.value)
	}
	d.change(interfaceSet, 4, 0x10, kind)
	d.channel = d.readRadio(radioChannel) &^ 0xfff
}

// Tune changes the channel, always 20 MHz wide.
func (d *Driver) Tune(channel byte) bool {
	if channel < 1 || channel > 14 {
		return false
	}
	d.setPower(channel)
	d.change(bandwidth, 1, 0, 4)
	d.change(modem, 4, 1, 0)
	d.change(modem1, 4, 1, 0)
	d.change(analog, 4, 0, 1<<10)
	d.writeRadio(radioChannel, d.channel|uint32(channel)|1<<10)
	return !d.failed
}

// ofdmExtra is how much more than the base the slower rates have, from 6 to
// 54 Mbit/s, on one of the groups of channels.
var ofdmExtra = [groupsTotal][8]byte{
	{0x0c, 0x0c, 0x0c, 0x0a, 0x08, 0x06, 0x04, 0x02},
	{},
	{4, 4, 4, 4, 4, 2, 2, 0},
}

func (d *Driver) setPower(channel byte) {
	group := 2
	if channel <= 3 {
		group = 0
	} else if channel <= 9 {
		group = 1
	}
	cck := min(uint32(d.rom[romCCK+group]), fullPower)
	base := uint32(d.rom[romHT+group])
	for _, more := range [...]int{romOFDM} {
		base += uint32(d.rom[more+group] & 15)
	}
	d.change(0xe08, 4, 0xff00, cck<<8)
	d.change(0x86c, 4, 0xffffff00, cck<<8|cck<<16|cck<<24)
	var values [2]uint32
	for i := range 8 {
		var extra uint32
		switch d.rom[romOptions] & 7 {
		case 1:
			extra = uint32(ofdmExtra[group][i])
		case 2:
		case 3:
			extra = min(uint32(ofdmExtra[0][i]), uint32(d.rom[romMaximum+group]&15))
		default:
			extra = uint32(ofdmExtra[0][i])
		}
		values[i/4] |= min(base+extra, fullPower) << uint(i%4*8)
	}
	d.write32(0xe00, values[0])
	d.write32(0xe04, values[1])
}

func (d *Driver) gain(v uint32) {
	d.change(gainA, 4, 0x7f, v)
	d.change(gainB, 4, 0x7f, v)
}

// Follow has the adapter answer an access point, and hear no other. For zero,
// it hears all, but only their management.
func (d *Driver) Follow(network [6]byte) {
	if network == [6]byte{} {
		d.write16(takeData, 0)
		d.write32(receiveFilter, usualFilter)
		d.change(mediaStatus, 1, 3, 0)
		d.write8(clockReset, 3)
		d.change(beaconControl, 1, 8, 0x10)
		d.gain(0x20)
		if d.followed {
			d.joined(0)
			d.light(false)
		}
		d.followed = false
		return
	}
	d.gain(0x32)
	d.change(mediaStatus, 1, 3, 2)
	for i, b := range network {
		d.write8(bssid+uint16(i), uint32(b))
	}
	d.write8(rateRTS, 3)
	d.write16(takeData, 0xffff)
	d.write8(sendPause, 0)
	d.write16(beaconEvery, 100)
	d.write32(receiveFilter, usualFilter|onlyData|onlyBeacons)
	d.change(beaconControl, 1, 0x18, 8)
	// The firmware picks a rate from all of b and g, or from the slow ones of b
	// for groups.
	const everybody, access, valid, both = 4, 0, 0x80, 4 << 28
	put32(d.block[:], both|0x00f)
	d.block[4] = everybody | valid
	d.tell(6, d.block[:5])
	d.write8(rateFirst+everybody, 3)
	put32(d.block[:], both|0xff5)
	d.block[4] = access | valid
	d.tell(6, d.block[:5])
	d.write8(rateFirst+access, 11)
	d.joined(1)
	d.light(true)
	d.followed = true
}

// joined tells the firmware whether there is a network.
func (d *Driver) joined(yes byte) {
	d.block[0] = yes
	d.tell(2, d.block[:1])
}

func (d *Driver) Random(b []byte) { d.bus.Random(b) }

// Send returns when the adapter has the frame, not the receiver.
func (d *Driver) Send(frame []byte) bool {
	if len(frame) < 24 || len(frame) > len(d.out)-headerSize {
		return false
	}
	h := d.out[:headerSize]
	clear(h)
	group := frame[4]&1 != 0
	first := uint32(len(frame)) | headerSize<<16 | 1<<31 | 1<<27 | 1<<26
	if group {
		first |= 1 << 24
	}
	put32(h, first)
	const countsItself = 1 << 7
	if frame[0]&0x0c == 0x08 && !group && !setsUp(frame) {
		const bg = 4
		put32(h[4:], 1<<6|bg<<16)
		put32(h[16:], countsItself|8) // 24 Mbit/s for RTS
		put32(h[20:], 0x0001ff00|11)  // begins at 54 Mbit/s
	} else {
		const manage, b = 0x12, 6
		put32(h[4:], manage<<8|b<<16)
		put32(h[16:], countsItself|1<<8) // at 1 Mbit/s
	}
	h[15] = 0x80
	var sum uint16
	for i := 0; i < headerSize; i += 2 {
		sum ^= uint16(h[i]) | uint16(h[i+1])<<8
	}
	h[28], h[29] = byte(sum), byte(sum>>8)
	n := headerSize + copy(d.out[headerSize:], frame)
	if !d.bus.Send(d.out[:n]) {
		d.Lost++
		return false
	}
	return true
}

// setsUp is true for a frame of the handshake, which has to arrive.
func setsUp(frame []byte) bool {
	return frame[1]&0x40 == 0 && len(frame) > 32 && frame[30] == 0x88 && frame[31] == 0x8e
}

// Receive returns a frame and its signal in dBm, or nil. The frame is good
// until the next call.
func (d *Driver) Receive() ([]byte, int8) {
	for {
		if d.next+statusLine > d.size {
			d.next, d.size = 0, 0
			n := d.bus.Receive(d.in[:])
			if n < 0 {
				d.Lost++
			}
			if n < statusLine {
				return nil, 0
			}
			d.size = n
		}
		line := d.in[d.next:d.size]
		status := get32(line)
		length, more := int(status&0x3fff), int(status>>16&15)*8
		end := statusLine + more + int(status>>24&3) + length
		if length == 0 || end > len(line) {
			d.next = d.size
			continue
		}
		d.next += (end + 127) &^ 127
		if status&(1<<14|1<<15) != 0 || length < 14 {
			continue
		}
		signal := int8(-100)
		if more >= 8 && status&(1<<26) != 0 {
			signal = d.signal(line[statusLine:], get32(line[12:])&0x3f)
		}
		return line[end-length : end], signal
	}
}

func (d *Driver) signal(b []byte, rate uint32) int8 {
	if rate > 3 {
		return int8(int(b[4]>>1) - 110)
	}
	v := int(b[5])
	steps := [4]int{16, -12, -26, -46}
	if d.strongCCK {
		return int8(max(steps[v>>5&3]-v&0x1f<<1, -110))
	}
	return int8(max(steps[v>>6]-v&0x3e, -110))
}
