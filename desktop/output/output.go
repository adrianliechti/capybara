// Package output has what a desktop is connected to: screens that show its
// picture, and the keyboards and pointers in front of them. A driver is a
// Screen, a source of events, or both, as VNC is.
package output

import (
	"image"

	"github.com/adrianliechti/capybara/desktop/canvas"
)

// Screen shows a picture.
type Screen interface {
	// Size returns the pixels. After a Resized event it is another.
	Size() (w, h int)
	// Show takes the picture and says which parts are new. The picture is only
	// valid during the call. A screen that has a clock of its own returns when
	// it can take the next one, and tells so.
	Show(m *canvas.Image, changed []image.Rectangle) (paced bool, err error)
	Close() error
}

// The events of input devices. The codes are those of Linux.
type (
	Key struct {
		Code int
		Down bool
	}
	// Move goes to a place, from 0 to 1 of the screen.
	Move struct{ X, Y float64 }
	// Shift moves by a number of pixels.
	Shift  struct{ X, Y float64 }
	Button struct {
		Code int
		Down bool
	}
	// Scroll turns the wheel. One notch is 1, down and right are positive.
	Scroll struct{ X, Y float64 }
	// Resized says that the screen has another size.
	Resized struct{}
)

// Handler gets the events, from any goroutine.
type Handler func(event any)
