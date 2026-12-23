//go:build ignore

// A disposable Roomette image for the two-architecture integration test.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"syscall"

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

func main() {
	const sysShadow = 0x4342
	if version, _, errno := syscall.RawSyscall(sysShadow, 0, 0, 0); errno == 0 && version != 0 {
		boot(newCodeScript)
		boot(initScript)
		os.Setenv("ROOMETTE_ACCEL", "on")
		os.Setenv("ROOMETTE_DEBUG", "direct=1")
		boot(newCodeScript)
	}
	boot(initScript)
}

func boot(script string) {
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel: roomette.Bundle, Memory: 128 << 20, Console: os.Stdout,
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
