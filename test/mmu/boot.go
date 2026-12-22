//go:build ignore

// A disposable Roomette image for the two-architecture integration test.
package main

import (
	_ "embed"
	"fmt"
	"os"

	"github.com/adrianliechti/roomette"
)

//go:embed probe-arm64
var arm64Probe []byte

//go:embed probe-amd64
var amd64Probe []byte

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
	err := runLinux(roomette.Config{
		Kernel: roomette.Bundle, Memory: 128 << 20, Console: os.Stdout,
		InitFiles: map[string][]byte{
			"init":        []byte(initScript),
			"probe-arm64": arm64Probe,
			"probe-amd64": amd64Probe,
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
