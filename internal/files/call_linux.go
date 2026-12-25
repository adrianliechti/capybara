package files

import (
	"runtime"
	"syscall"
	"unsafe"
)

// Control is available to the management service and, with read-only
// access to project inputs, the bundled Compose launcher.
func Control(op uintptr, name string, offset uint64, data []byte) (int, error) {
	const sysControl, controlFiles = 0x4350, 7
	path, err := Path(name)
	if err != nil {
		return 0, err
	}
	raw := append([]byte(path), 0)
	n, _, errno := syscall.RawSyscall6(sysControl, controlFiles, op, uintptr(unsafe.Pointer(&raw[0])), uintptr(offset), uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)))
	runtime.KeepAlive(raw)
	runtime.KeepAlive(data)
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}
