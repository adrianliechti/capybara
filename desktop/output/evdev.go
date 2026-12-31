package output

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/desktop/internal/device"
)

// Input has the keyboards, mice and tablets of the machine, through the
// kernel's own interface (/dev/input/event*).
type Input struct {
	handle  Handler
	mu      sync.Mutex
	devices map[string]*os.File
	others  map[string]bool // that are not for a desktop
	done    chan struct{}
}

const (
	evSync, evKey, evRelative, evAbsolute = 0, 1, 2, 3

	evKeyState = 0x80604518 // EVIOCGKEY(96)
	evGrab     = 0x40044590
)

func evBits(kind int) uintptr { return 0x80604520 + uintptr(kind) }

type evAxis struct{ value, min, max, fuzz, flat, resolution int32 }

// NewInput opens all devices, and those that are plugged in later.
func NewInput(handle Handler) *Input {
	in := &Input{handle: handle, devices: map[string]*os.File{}, done: make(chan struct{})}
	in.scan()
	// A kernel without a list of the devices has the same ones all the time.
	if _, err := os.ReadDir("/dev/input"); err == nil {
		go func() {
			for t := time.NewTicker(2 * time.Second); ; {
				select {
				case <-t.C:
					in.scan()
				case <-in.done:
					t.Stop()
					return
				}
			}
		}()
	}
	return in
}

// Count returns the number of devices.
func (in *Input) Count() int {
	in.mu.Lock()
	defer in.mu.Unlock()
	return len(in.devices)
}

func (in *Input) scan() {
	paths, _ := filepath.Glob("/dev/input/event*")
	if paths == nil {
		for i := range 8 {
			paths = append(paths, fmt.Sprintf("/dev/input/event%d", i))
		}
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	others := in.others
	in.others = map[string]bool{}
	for _, path := range paths {
		if in.devices[path] != nil {
			continue
		}
		if others[path] {
			in.others[path] = true
			continue
		}
		f, err := os.OpenFile(path, os.O_RDONLY, 0)
		if err != nil {
			continue
		}
		d := &evDevice{f: f, handle: in.handle}
		if !d.open() {
			f.Close()
			in.others[path] = true
			continue
		}
		in.devices[path] = f
		go func() {
			d.read()
			f.Close()
			in.mu.Lock()
			delete(in.devices, path)
			in.mu.Unlock()
		}()
	}
}

func (in *Input) Close() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	close(in.done)
	for _, f := range in.devices {
		f.Close()
	}
	return nil
}

type evDevice struct {
	f        *os.File
	handle   Handler
	absolute bool
	axes     [2]evAxis
	down     [96]byte
	place    [2]float64
	step     [2]int32
	moved    bool
	dropped  bool
}

func (d *evDevice) open() bool {
	var types, keys, axes [96]byte
	if device.Call(d.f, evBits(evSync), unsafe.Pointer(&types)) != nil {
		return false
	}
	has := func(bits *[96]byte, code int) bool { return bits[code/8]>>(code%8)&1 != 0 }
	device.Call(d.f, evBits(evKey), unsafe.Pointer(&keys))
	if has(&types, evAbsolute) {
		device.Call(d.f, evBits(evAbsolute), unsafe.Pointer(&axes))
		const finger, joystick = 0x145, 0x120
		if has(&keys, finger) || has(&keys, joystick) || !has(&axes, 0) || !has(&axes, 1) {
			return has(&keys, 30) // an A makes it a keyboard
		}
		d.absolute = true
		for i := range d.axes {
			if device.Call(d.f, 0x80184540+uintptr(i), unsafe.Pointer(&d.axes[i])) != nil || d.axes[i].max <= d.axes[i].min {
				return false
			}
			d.place[i] = d.scale(i, d.axes[i].value)
		}
	}
	if !d.absolute && !has(&types, evRelative) && !has(&types, evKey) {
		return false
	}
	// A text console must not have what is typed here as well.
	one := uintptr(1)
	if c, err := d.f.SyscallConn(); err == nil {
		c.Control(func(fd uintptr) { syscall.Syscall(syscall.SYS_IOCTL, fd, evGrab, one) })
	}
	return true
}

func (d *evDevice) scale(axis int, value int32) float64 {
	a := &d.axes[axis]
	return min(max(float64(value-a.min)/float64(a.max-a.min), 0), 1)
}

func (d *evDevice) read() {
	defer d.release()
	const size = 24
	var buf [64 * size]byte
	for {
		n, err := d.f.Read(buf[:])
		if err != nil || n < size {
			return
		}
		for b := buf[:n]; len(b) >= size; b = b[size:] {
			d.event(int(binary.LittleEndian.Uint16(b[16:])), int(binary.LittleEndian.Uint16(b[18:])), int32(binary.LittleEndian.Uint32(b[20:])))
		}
	}
}

func (d *evDevice) event(kind, code int, value int32) {
	const dropped = 3
	switch {
	case kind == evSync && code == dropped:
		d.dropped = true
	case kind == evSync && d.dropped:
		// Some events are lost. The state of the keys tells which matter.
		d.dropped, d.step = false, [2]int32{}
		var now [96]byte
		if device.Call(d.f, evKeyState, unsafe.Pointer(&now)) == nil {
			for code := range 8 * len(now) {
				d.key(code, now[code/8]>>(code%8)&1 != 0)
			}
		}
	case d.dropped:
	case kind == evSync:
		d.move()
	case kind == evKey && value < 2: // clients repeat keys themselves
		d.move()
		d.key(code, value != 0)
	case kind == evRelative:
		switch code {
		case 0, 1:
			d.step[code] += value
		case 6:
			d.handle(Scroll{X: float64(value)})
		case 8:
			d.handle(Scroll{Y: -float64(value)})
		}
	case kind == evAbsolute && d.absolute && code < 2:
		d.place[code], d.moved = d.scale(code, value), true
	}
}

func (d *evDevice) move() {
	if d.moved {
		d.moved = false
		d.handle(Move{d.place[0], d.place[1]})
	}
	if d.step != [2]int32{} {
		d.handle(Shift{float64(d.step[0]), float64(d.step[1])})
		d.step = [2]int32{}
	}
}

func (d *evDevice) key(code int, down bool) {
	if code >= 8*len(d.down) || (d.down[code/8]>>(code%8)&1 != 0) == down {
		return
	}
	d.down[code/8] ^= 1 << (code % 8)
	const left, last, touch = 0x110, 0x117, 0x14a
	switch {
	case code < 0x100:
		d.handle(Key{code, down})
	case code >= left && code <= last:
		d.handle(Button{code, down})
	case code == touch:
		d.handle(Button{left, down})
	}
}

// release lets go of everything when the device is unplugged.
func (d *evDevice) release() {
	for code := range 8 * len(d.down) {
		d.key(code, false)
	}
}
