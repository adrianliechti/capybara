// Package device calls the drivers of the kernel behind files in /dev.
package device

import (
	"bytes"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Call does a request with a struct for its argument, or nil.
func Call(f *os.File, request uintptr, arg unsafe.Pointer) error {
	c, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := c.Control(func(fd uintptr) {
		for {
			_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, uintptr(arg))
			if errno != syscall.EINTR && errno != syscall.EAGAIN {
				return
			}
		}
	}); err != nil {
		return err
	}
	runtime.KeepAlive(arg)
	if errno != 0 {
		return errno
	}
	return nil
}

// Never true, so that the compiler keeps lists off the stack, which can move.
var (
	never bool
	heap  unsafe.Pointer
)

// Address is how a struct refers to a list. The caller keeps it alive.
func Address[T any](s []T) uint64 {
	if len(s) == 0 {
		return 0
	}
	if never {
		heap = unsafe.Pointer(&s[0])
	}
	return uint64(uintptr(unsafe.Pointer(&s[0])))
}

// Map maps the memory of a buffer in /dev/dri.
func Map(f *os.File, offset uint64, size int) (data []byte, err error) {
	c, err := f.SyscallConn()
	if err != nil {
		return nil, err
	}
	if err2 := c.Control(func(fd uintptr) {
		data, err = syscall.Mmap(int(fd), int64(offset), size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	}); err2 != nil {
		err = err2
	}
	return data, err
}

// Free gives a buffer of /dev/dri back.
func Free(f *os.File, handle uint32, data []byte) {
	if data != nil {
		syscall.Munmap(data)
	}
	arg := [2]uint32{handle}
	Call(f, 0x40086409, unsafe.Pointer(&arg)) // GEM_CLOSE
}

// Driver returns the name of the driver behind /dev/dri.
func Driver(f *os.File) (string, error) {
	var v struct {
		major, minor, patch, _              uint32
		nameLen, name, dateLen, date, dl, d uint64
	}
	name := make([]byte, 64)
	v.nameLen, v.name = uint64(len(name)), Address(name)
	err := Call(f, 0xc0406400, unsafe.Pointer(&v))
	name, _, _ = bytes.Cut(name[:min(v.nameLen, 64)], []byte{0})
	return string(name), err
}
