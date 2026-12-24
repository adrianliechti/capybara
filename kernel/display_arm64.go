//go:build baremetal

package main

// The HDMI console of a Raspberry Pi. The firmware chooses the mode.
func initDisplay() bool {
	width, height := uint32(1280), uint32(720)
	if mode := [2]uint32{}; property(0x40003, mode[:]) && mode[0] >= 640 && mode[1] >= 400 {
		width, height = mode[0], mode[1]
	}
	message := [...]uint32{
		0, 0,
		0x48003, 8, 0, width, height, // physical size
		0x48004, 8, 0, width, height, // virtual size
		0x48009, 8, 0, 0, 0, // offset
		0x48005, 4, 0, 32, // depth
		0x48006, 4, 0, 0, // BGR
		0x48007, 4, 0, 2, // ignore alpha
		0x40001, 8, 0, 4096, 0, // allocate
		0x40008, 4, 0, 0, // pitch
		0,
	}
	if !properties(message[:]) {
		return false
	}
	width, height = message[5], message[6]
	base, size, pitch := uint64(message[32]&0x3fffffff), uint64(message[33]), uint64(message[37])
	if width < 640 || width > 4096 || height < 400 || height > 2160 || base < piLow || base+size > 1<<30 ||
		pitch < 2*uint64(width) || pitch*uint64(height) > size {
		return false
	}
	p := &pixels
	// Some firmware reports 32 bits but has a pitch for 16.
	p.Half = message[20] == 16 || pitch < 4*uint64(width)
	if base%4 != 0 || pitch%2 != 0 || !p.Half && pitch%4 != 0 {
		return false
	}
	p.Swapped = message[24] == 1
	mapUncached(base, size)
	p.start(direct(uintptr(base)), int(width), int(height), int(pitch))
	return true
}
