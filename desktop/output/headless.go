package output

import (
	"image"

	"github.com/adrianliechti/capybara/desktop/canvas"
)

// Headless is a screen that nobody sees, for tests and beside VNC.
type Headless struct{ W, H int }

func (h *Headless) Size() (int, int) { return h.W, h.H }

func (h *Headless) Show(*canvas.Image, []image.Rectangle) (bool, error) { return false, nil }

func (h *Headless) Close() error { return nil }
