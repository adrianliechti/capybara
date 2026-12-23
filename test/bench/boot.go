//go:build ignore

// A disposable Roomette image that times Linux programs of the CPU that
// Capybara runs on. See test/bench_test.go.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"os"

	"github.com/adrianliechti/roomette"
)

//go:embed probe
var probe []byte

const initScript = `#!/bin/busybox sh
export GOMAXPROCS=1
/bin/busybox mount -t proc proc /proc
/probe
exec /bin/busybox poweroff -f
`

func main() {
	err := roomette.Run(context.Background(), roomette.Config{
		Kernel: roomette.Bundle, Memory: 128 << 20, Console: os.Stdout,
		InitFiles: map[string][]byte{"init": []byte(initScript), "probe": probe},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
