package usb

// Radio is the USB side of a Wi-Fi adapter, for its driver.
type Radio struct{ device *Device }

// NextRadio returns an adapter that nobody has opened yet, or nil.
func (b *Bus) NextRadio() *Device {
	for i := range b.devices {
		if d := &b.devices[i]; d.kind == radio && !d.held && !d.Gone {
			return d
		}
	}
	return nil
}

// Open reserves the device until Close, also when it is gone.
func (r *Radio) Open(d *Device) {
	r.device = d
	d.held = true
}

func (r *Radio) Close() {
	r.device.held = false
	r.device = nil
}

func (r *Radio) Gone() bool { return r.device == nil || r.device.Gone }

func (r *Radio) Read(register uint16, b []byte) bool {
	return !r.Gone() && r.device.controlTransfer(0xc0, 5, register, 0, b) == len(b)
}

func (r *Radio) Write(register uint16, b []byte) bool {
	return !r.Gone() && r.device.controlTransfer(0x40, 5, register, 0, b) == len(b)
}

func (r *Radio) Send(b []byte) bool {
	if r.Gone() {
		return false
	}
	d := r.device
	// A short packet, which may be empty, ends the frame.
	if d.Host.Transfer(d, &d.Out, b, true) != len(b) ||
		len(b)%int(d.Out.Packet) == 0 && d.Host.Transfer(d, &d.Out, nil, true) != 0 {
		d.clear(&d.Out)
		return false
	}
	return true
}

func (r *Radio) Receive(b []byte) int {
	if r.Gone() {
		return -1
	}
	d := r.device
	n := d.Host.Transfer(d, &d.In, b, false)
	if n == Again {
		return 0
	}
	if n < 0 {
		d.clear(&d.In)
		return -1
	}
	return n
}
