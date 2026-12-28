//go:build ignore

// A disposable Roomette image for the two-architecture integration test.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"github.com/adrianliechti/roomette"
)

//go:embed probe-arm64
var arm64Probe []byte

//go:embed probe-amd64
var amd64Probe []byte

//go:embed newcode
var newCode []byte

// Programs that rewrite their code run only with the shadow MMU, once on
// the side that Roomette chooses and once directly throughout. Capybara
// reports the counters of the last guest.
const newCodeScript = `#!/bin/busybox sh
/bin/busybox mount -t proc proc /proc
/newcode
exec /bin/busybox poweroff -f
`

const initScript = `#!/bin/busybox sh
export GOMAXPROCS=1
/bin/busybox mount -t proc proc /proc
for probe in /probe-arm64 /probe-amd64; do
    if "$probe" breakpoint >/tmp/trap 2>&1 || ! /bin/busybox grep -q SIGTRAP /tmp/trap; then
        echo "Missing Linux SIGTRAP from $probe"
        exec /bin/busybox poweroff -f
    fi
done
/probe-arm64 && /probe-amd64 arm64 && /probe-arm64 amd64 && echo 'MMU sequence complete'
exec /bin/busybox poweroff -f
`

const sysShadow = 0x4342

// Several Roomette guests can live in a single process. A second open
// must leave the first guest's RAM alone until its reservation is gone.
func checkShadowOwner() error {
	const page = 4096
	mem, err := syscall.Mmap(-1, 0, 3*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return err
	}
	open := func(offset int) syscall.Errno {
		_, _, errno := syscall.RawSyscall(sysShadow, 1, uintptr(unsafe.Pointer(&mem[offset])), page)
		return errno
	}
	if errno := open(0); errno != 0 {
		return fmt.Errorf("first shadow open: %v", errno)
	}
	if err := syscall.Madvise(mem[:page], syscall.MADV_DONTNEED); err != nil {
		return err
	}
	if errno := open(page); errno != syscall.EBUSY {
		return fmt.Errorf("simultaneous shadow open: %v, want EBUSY", errno)
	}
	// Roomette's reservation extends past its RAM. Its next guest must
	// be able to open the accelerator again after this munmap.
	return syscall.Munmap(mem)
}

func main() {
	if version, _, errno := syscall.RawSyscall(sysShadow, 0, 0, 0); errno == 0 && version != 0 {
		if err := checkShadowOwner(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		boot(newCodeScript, roomette.Bundle)
		boot(initScript, roomette.Bundle)
		os.Setenv("ROOMETTE_ACCEL", "on")
		os.Setenv("ROOMETTE_DEBUG", "direct=1")
		boot(newCodeScript, roomette.Bundle)
		boot(initScript, roomette.Bundle)
	}
	// A kernel that does not offer to make the time of the CPU's own counter,
	// as in older versions of Roomette, has Capybara trap reads of it.
	boot(initScript, bytes.Replace(roomette.Bundle, []byte(" kw.tsc="), []byte(" no.tsc="), 1))
}

func boot(script string, kernel []byte) {
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel: kernel, Memory: 128 << 20, Console: os.Stdout,
		InitFiles: map[string][]byte{
			"init":        []byte(script),
			"newcode":     newCode,
			"probe-arm64": arm64Probe,
			"probe-amd64": amd64Probe,
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
