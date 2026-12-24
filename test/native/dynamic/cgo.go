//go:build ignore

// Call into a shared C library, then back into Go on the same thread.
package main

/*
#cgo LDFLAGS: -L${SRCDIR} -lcount
extern int invoke(int (*)(int), int);
extern int twice(int);
static int call(int n) { return invoke(twice, n); }
*/
import "C"

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
)

//export twice
func twice(n C.int) C.int { return n * 2 }

func main() {
	runtime.LockOSThread()
	if C.call(2) != 84 {
		panic("cgo callback")
	}
	if len(os.Args) == 1 {
		child := exec.Command(os.Args[0], "child")
		if out, err := child.CombinedOutput(); err != nil || string(out) != "cgo ok\n" {
			panic(fmt.Sprintf("cgo child: %v %s", err, out))
		}
	}
	if C.call(1) != 86 {
		panic("lost C thread-local data")
	}
	fmt.Println("cgo ok")
}
