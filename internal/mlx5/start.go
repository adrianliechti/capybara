package mlx5

const (
	queryCaps   = 0x100
	initAdapter = 0x102
	teardown    = 0x103
	enable      = 0x104
	disable     = 0x105
	queryPages  = 0x107
	managePages = 0x108
	queryISSI   = 0x10a
	setISSI     = 0x10b
	queryVPort  = 0x754
)

// A device owns the firmware pages of just its own PCI function.
// No port-wide configuration or firmware changes are needed.
type Device struct {
	commandPort
	queuesState
	MAC      [6]byte
	Revision uint32
	Build    uint16
	loans
	enabled, initialized bool
}

// Start negotiates the command protocol before granting DMA memory
// to firmware. The device has to support Ethernet and 4 KiB pages.
func (d *Device) Start(bus Bus) string {
	if msg := d.open(bus); msg != "" {
		return msg
	}
	d.Revision = bus.Read(0)
	d.Build = uint16(bus.Read(4))
	if msg := d.simple(enable); msg != "" {
		return msg
	}
	d.enabled = true
	info, msg := d.execute(d.request(queryISSI, 0, 16), 112)
	if msg != "" {
		return msg
	}
	if get32(info[108:])&2 == 0 {
		return "no ISSI 1"
	}
	in := d.request(setISSI, 0, 16)
	put16(in[10:], 1)
	if _, msg = d.execute(in, 16); msg != "" {
		return msg
	}
	if msg = d.provision(1); msg != "" {
		return msg
	}
	info, msg = d.execute(d.request(queryCaps, 1, 16), 0x1010)
	if msg != "" {
		return msg
	}
	caps := info[16:]
	if caps[0x36]&3 != 1 {
		return "not an Ethernet function"
	}
	if get16(caps[0x92:]) != 0 {
		return "unsupported UAR page size"
	}
	if caps[0x34]&2 == 0 || caps[0x70]&0x80 == 0 ||
		caps[0x19] < logRing || caps[0x1c] < logEvents || caps[0x7b]&31 < logRing {
		return "unsupported Ethernet queue layout"
	}
	d.logBF = caps[0x4d] & 31
	d.logAddresses = caps[0x7f] & 31
	if caps[0x43]&8 != 0 { // Ethernet offload capabilities
		info, msg = d.execute(d.request(queryCaps, 3, 16), 0x1010)
		if msg != "" {
			return msg
		}
		d.Checksums = info[16]&0x80 != 0
	}
	if msg = d.provision(2); msg != "" {
		return msg
	}
	if _, msg = d.execute(d.request(initAdapter, 0, 32), 16); msg != "" {
		return msg
	}
	d.initialized = true
	info, msg = d.execute(d.request(queryVPort, 0, 16), 0x110)
	if msg != "" {
		return msg
	}
	d.blockedLoopback = info[19]&2 != 0
	d.inlineMode = info[16] & 7
	copy(d.MAC[:], info[0x106:0x10c])
	if d.MAC == [6]byte{} || d.MAC[0]&1 != 0 {
		return "invalid Ethernet address"
	}
	return ""
}

// Stop is best effort after a problem. The caller always disables
// PCI bus mastering before releasing any of the DMA memory.
func (d *Device) Stop() string {
	d.active = false
	if d.bus == nil || d.stalled {
		return "command queue unavailable"
	}
	if msg := d.release(); msg != "" {
		return msg
	}
	if d.initialized {
		if msg := d.simple(teardown); msg != "" {
			return msg
		}
		d.initialized = false
	}
	if msg := d.reclaim(d.Pages); msg != "" {
		return msg
	}
	if d.enabled {
		if msg := d.simple(disable); msg != "" {
			return msg
		}
		d.enabled = false
	}
	d.bus.Write(cmdLow, uint32(d.base)|1<<8)
	d.bus.Barrier()
	d.stalled = true
	return ""
}
