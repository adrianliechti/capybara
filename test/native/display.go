//go:build ignore

// A tiny native display client, independent of any game data.
package main

import (
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/display"
)

func check(got, want error) {
	if got != want {
		panic(fmt.Sprintf("display returned %v, want %v", got, want))
	}
}

func main() {
	switch os.Args[1] {
	case "denied":
		_, err := display.New(1, 1)
		check(err, syscall.EPERM)
		return
	case "busy":
		_, err := display.New(1, 1)
		check(err, syscall.EBUSY)
		_, _, errRead := syscall.Syscall(display.Syscall, display.Read, 0, 1)
		check(errRead, syscall.EPERM)
		return
	}

	_, err := display.New(0, 4)
	check(err, syscall.EINVAL)
	_, err = display.New(641, 480)
	check(err, syscall.EINVAL)
	w, err := display.New(4, 3)
	check(err, nil)
	_, err = display.New(4, 3)
	check(err, syscall.EBUSY)
	var events [display.MaxEvents + 1]display.Event
	_, err = w.Read(events[:])
	check(err, syscall.EINVAL)
	_, _, badRead := syscall.Syscall(display.Syscall, display.Read, 0, 1)
	check(badRead, syscall.EFAULT)
	_, _, badSize := syscall.Syscall(display.Syscall, display.Present, 0, 1)
	check(badSize, syscall.EINVAL)

	for i := range w.Pixels {
		w.Pixels[i] = 0xffffff
	}
	for {
		err = w.Present()
		if err != syscall.EAGAIN {
			check(err, nil)
			break
		}
		time.Sleep(time.Millisecond)
	}
	_, _, badBuffer := syscall.Syscall(display.Syscall, display.Present, 0, 4*4*3)
	check(badBuffer, syscall.EFAULT)
	if os.Args[1] == "close" {
		check(w.Close(), nil)
		check(w.Present(), syscall.EPERM)
		return
	}
	fmt.Println("display acquired")
	for {
		time.Sleep(time.Second)
	}
}
