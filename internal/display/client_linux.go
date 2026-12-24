package display

import (
	"runtime"
	"syscall"
	"unsafe"
)

// A Window belongs to one native process. The kernel also releases it on
// exit or exec, including when a program crashes.
type Window struct {
	Pixels []uint32
}

func New(width, height int) (*Window, error) {
	if _, _, err := syscall.Syscall(Syscall, Open, uintptr(width), uintptr(height)); err != 0 {
		return nil, err
	}
	return &Window{Pixels: make([]uint32, width*height)}, nil
}

func (w *Window) Present() error {
	_, _, err := syscall.Syscall(Syscall, Present, uintptr(unsafe.Pointer(unsafe.SliceData(w.Pixels))), uintptr(len(w.Pixels)*4))
	runtime.KeepAlive(w)
	if err != 0 {
		return err
	}
	return nil
}

func (w *Window) Read(events []Event) (int, error) {
	n, _, err := syscall.Syscall(Syscall, Read, uintptr(unsafe.Pointer(unsafe.SliceData(events))), uintptr(len(events)))
	runtime.KeepAlive(events)
	if err != 0 {
		return 0, err
	}
	return int(n), nil
}

// Play queues signed stereo PCM. A display may have no speakers.
// A full output queue returns EAGAIN without slowing down the caller.
func (w *Window) Play(samples [][2]int16) error {
	_, _, err := syscall.Syscall(Syscall, Play, uintptr(unsafe.Pointer(unsafe.SliceData(samples))), uintptr(len(samples)))
	runtime.KeepAlive(samples)
	if err != 0 {
		return err
	}
	return nil
}

func (w *Window) Close() error {
	if _, _, err := syscall.Syscall(Syscall, Close, 0, 0); err != 0 {
		return err
	}
	w.Pixels = nil
	return nil
}
