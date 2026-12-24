//go:build doom

// DOOM runs as one native Capybara process. The platform code exchanges
// one complete game frame for a snapshot of the controls at each tic.
// During a transition the engine can draw without requesting input.
package main

/*
#cgo CFLAGS: -std=gnu11 -DNORMALUNIX -DLINUX -DSNDSRV
#cgo LDFLAGS: -lm
#include <stdlib.h>
#include "port.h"
*/
import "C"

import (
	"os"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/guest/doom/input"
)

type gameFrame struct {
	Palette [256][3]byte
	Pixels  [200][320]byte
	Sound   [C.SAMPLE_RATE / C.TICKS_PER_SECOND][2]int16
}

type frontend interface {
	exchange(frame *gameFrame, readInput bool) input.State
}

var (
	_      [C.sizeof_controls]byte = [unsafe.Sizeof(input.State{})]byte{}
	_      [C.sizeof_frame]byte    = [unsafe.Sizeof(gameFrame{})]byte{}
	screen frontend
	next   time.Time
)

//export display
func display(f *C.frame, keys *C.controls) {
	if screen == nil {
		screen = openDisplay()
	}
	state := screen.exchange((*gameFrame)(unsafe.Pointer(f)), keys != nil)
	if keys != nil {
		*(*input.State)(unsafe.Pointer(keys)) = state
	}
	const tick = time.Second / C.TICKS_PER_SECOND
	if time.Until(next) < -tick {
		next = time.Now()
	}
	time.Sleep(time.Until(next))
	next = next.Add(tick)
}

func prompt(code string) {
	var text [17]byte
	copy(text[:], code)
	C.cheat_prompt((*C.char)(unsafe.Pointer(&text[0])))
}

func main() {
	// The engine keeps argv for its entire lifetime.
	args := make([]*C.char, len(os.Args)+1)
	for i, arg := range os.Args {
		args[i] = C.CString(arg)
	}
	C.run(C.int(len(os.Args)), &args[0])
}
