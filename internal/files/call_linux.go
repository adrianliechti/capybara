package files

import (
	"runtime"
	"syscall"
	"unsafe"
)

// Control is available to the management service and, with read-only
// access to project inputs, the bundled Compose launcher.
func Control(op uintptr, name string, offset uint64, data []byte) (int, error) {
	path, err := Path(name)
	if err != nil {
		return 0, err
	}
	return call(7, op, path, offset, data)
}

// ShareControl pins the accepted socket for every file operation. The
// kernel derives the client address from that socket, even on reconnect.
// Only nfsd can use this service. It has no general management access.
func ShareControl(conn syscall.RawConn) FS {
	return func(op uintptr, name string, off uint64, data []byte) (int, error) {
		var n int
		var err error
		if e := conn.Control(func(fd uintptr) {
			n, err = call(14|fd<<32, op, name, off, data)
		}); e != nil {
			return 0, e
		}
		return n, err
	}
}

func call(service, op uintptr, name string, offset uint64, data []byte) (int, error) {
	const sysControl = 0x4350
	raw := append([]byte(name), 0)
	n, _, errno := syscall.RawSyscall6(sysControl, service, op, uintptr(unsafe.Pointer(&raw[0])), uintptr(offset), uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)))
	runtime.KeepAlive(raw)
	runtime.KeepAlive(data)
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}
