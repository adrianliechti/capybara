//go:build baremetal

package main

// The USB ports of a Raspberry Pi, with a keyboard and disks. The drivers are
// in internal/usb and kernel/pi.

// The controllers have a lock of their own, since a guest's CPU waits for its
// disk while CPU 0 looks after the keyboard and the ports. Whoever has it does
// not wait for the kernel's.
var usbLock struct{ next, serving uint32 }

func lockUSB()   { acquire(&usbLock) }
func unlockUSB() { releaseLock(&usbLock) }

func breatheUSB() {
	unlockUSB()
	serve()
	lockUSB()
}

const bulkMemory = directMap + diskMemory

var (
	usbStarted bool
	usbReady   bool // a controller runs
	usbNext    uint64
	usbScan    uint64
	mainUnit   = -1 // the USB disk that is the main disk
)

func usesUSB() bool { return mainUnit >= 0 }

func startUSB() {
	if usbStarted {
		return
	}
	usbStarted = true
	initUnits()
	if board == pi4 {
		if usb := startPCIe(); usb != 0 {
			controllers[0].careful = true
			usbReady = controllers[0].init(usb, xMemory, ^uintptr(directMap)+1)
		}
		return
	}
	base, bus := rp1Windows()
	if base == 0 {
		return
	}
	powerUSB(base)
	for i := range controllers {
		at := base + 0x200000 + uintptr(i)*0x100000
		hostUSB(at)
		if controllers[i].init(at, xMemory+uintptr(i)*xStride, bus-directMap) {
			usbReady = true
		}
	}
}

// pollUSB runs on CPU 0. Others can have the kernel while it waits for devices.
func pollUSB(now uint64) {
	if now < usbNext {
		return
	}
	usbNext = now + frequency()/1000
	had := devices.Keyboard != nil
	look := now >= usbScan
	letGo()
	devices.Keys(uint32(milliseconds()), routeKey, false)
	if look {
		devices.CheckPorts(uint32(milliseconds()))
		for i := range units {
			u := &units[i]
			if u.takeDisk() {
				u.disk.Start()
			}
		}
	}
	takeBack()
	if !look {
		return
	}
	usbScan = counter() + frequency()/2
	news := pollUnits()
	if has := devices.Keyboard != nil; has != had {
		news = true
		if has {
			printText("\nUSB keyboard connected.\n")
		} else {
			printText("\nUSB keyboard disconnected.\n")
		}
	}
	if news && greeted && attached == nil && foreground == nil {
		console.Redraw()
	}
}

// takeDisk has a disk that nobody has yet, unless there already is one.
func (u *unit) takeDisk() bool {
	if u.Device == nil {
		d := devices.NextDisk()
		if d == nil {
			return false
		}
		u.disk.Open(d)
		u.Device, u.slow = &u.disk, true
	}
	return true
}

// pollWaiting is for CPU 0 while it waits for a disk.
func pollWaiting() {
	if !onPi() {
		return
	}
	if usbReady {
		devices.Keys(uint32(milliseconds()), routeKey, true)
	}
	lock()
	sendSerial()
	unlock()
}

func routeKey(ch byte) {
	lock()
	route(ch)
	unlock()
}

// findUSBDisk looks for a disk that can be the main one, if there is no other.
func findUSBDisk() bool {
	startUSB()
	start := counter()
	second := frequency()
	for usbReady {
		devices.CheckPorts(uint32(milliseconds()))
		open := false
		for i := range units {
			u := &units[i]
			switch {
			case !u.takeDisk() || u.disk.Problem() != "" || u.disk.Gone():
			case !u.disk.Start():
				open = true
			case u.volume.Found(&u.disk) || u.skipBoot():
				mainUnit = i
				u.main, u.ready, drives.slow = true, true, true
				return true
			}
		}
		// Drives that turn take some seconds.
		if passed := counter() - start; passed > 15*second || passed > 2*second && !open {
			break
		}
		working()
		delayMicros(10000)
	}
	return false
}
