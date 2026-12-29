//go:build baremetal

package main

const (
	ioBase       = directMap // for rp1.go
	xMemory      = directMap + xhciMemory
	xControllers = 2
)

func startControllers() bool {
	if onPC() {
		return startPCIControllers()
	}
	enableWifi()
	initUnits()
	for i := range controllers {
		controllers[i].bulk = directMap + diskMemory + uintptr(i)*xSlots*xBulk
	}
	if board == pi4 {
		usb := startPCIe()
		controllers[0].careful = true
		some := usb != 0 && controllers[0].init(usb, xMemory, ^uintptr(directMap)+1)
		return startTypeC() || some
	}
	base, bus := rp1Windows()
	if base == 0 {
		return startTypeC()
	}
	powerUSB(base)
	some := false
	for i := range controllers {
		at := base + 0x200000 + uintptr(i)*0x100000
		hostUSB(at)
		if controllers[i].init(at, xMemory+uintptr(i)*xStride, bus-directMap) {
			some = true
		}
	}
	return startTypeC() || some
}
