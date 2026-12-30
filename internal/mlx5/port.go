package mlx5

// Firmware distinguishes the function's virtual port from the physical
// uplink. The low nibble is the current state, the high nibble is policy.
func (d *Device) portState(mode uint16) (bool, string) {
	if !d.initialized {
		return false, "ConnectX offline"
	}
	out, msg := d.execute(d.request(queryPortState, mode, 16), 20)
	if msg != "" {
		return false, msg
	}
	switch out[15] & 15 {
	case 0:
		return false, ""
	case 1:
		return true, ""
	}
	return false, "unknown ConnectX port state"
}

// Link reports the function's virtual port.
func (d *Device) Link() (bool, string) { return d.portState(0) }

// Uplink reports the physical port, even if the virtual port is down.
func (d *Device) Uplink() (bool, string) { return d.portState(2) }

// LinkMbps reads the operational data rate from the Ethernet PTYS
// register. Zero means the firmware has no rate to report. Advertised
// protocols and cable capabilities cannot establish a negotiated rate.
func (d *Device) LinkMbps() (uint32, string) {
	if !d.initialized {
		return 0, "ConnectX offline"
	}
	const accessRegister, read, ptys = 0x805, 1, 0x5004
	const size = 16 + 64
	in := d.request(accessRegister, read, size)
	put16(in[10:], ptys)
	in[17] = 1 // first local port of this physical function
	in[19] = 4 // Ethernet
	out, msg := d.execute(in, size)
	if msg != "" {
		return 0, msg
	}
	return uint32(get16(out[22:])) * 100, ""
}

// RequireIsolation is a guard for offline tests. A dedicated, physically
// disconnected port is still required. Never interpret a failed query as
// proof that the link is down.
func (d *Device) RequireIsolation() string {
	if d.blockedLoopback {
		return "firmware disabled local loopback"
	}
	if up, msg := d.Link(); msg != "" {
		return msg
	} else if up {
		return "loopback needs an isolated virtual port"
	}
	if up, msg := d.Uplink(); msg != "" {
		return msg
	} else if up {
		return "loopback needs a disconnected uplink"
	}
	return ""
}
