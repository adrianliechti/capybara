//go:build doom && !doomweb

package main

import (
	"fmt"
	"log"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/guest/doom/input"
	panel "github.com/adrianliechti/capybara/internal/display"
)

type localDisplay struct {
	*panel.Window
	keyboard input.Local
	silent   bool
	events   [panel.MaxEvents]panel.Event
}

func openDisplay() frontend {
	w, err := panel.New(320, 240)
	if err != nil {
		log.Fatal("opening the local display: ", err)
	}
	fmt.Println("DOOM ready on local display")
	return &localDisplay{Window: w}
}

func (d *localDisplay) draw(f *gameFrame) {
	var colors [256]uint32
	for i, c := range f.Palette {
		colors[i] = uint32(c[0])<<16 | uint32(c[1])<<8 | uint32(c[2])
	}
	// The original 320x200 picture was shown at 4:3. Supply square
	// pixels to the OS so the same image fits every output.
	for y := range 240 {
		line := d.Pixels[y*320:][:320]
		for x, index := range f.Pixels[y*200/240] {
			line[x] = colors[index]
		}
	}
	if err := d.Present(); err != nil && err != syscall.EAGAIN {
		log.Fatal("presenting a frame: ", err)
	}
}

func (d *localDisplay) exchange(f *gameFrame, readInput bool) input.State {
	if f == nil {
		return input.State{}
	}
	d.draw(f)
	if !d.silent {
		if err := d.Play(f.Sound[:]); err != nil && err != syscall.EAGAIN {
			d.silent = true
			if err != syscall.ENODEV {
				log.Print("audio disabled: ", err)
			}
		}
	}
	if !readInput {
		return input.State{}
	}
	for {
		n, err := d.Read(d.events[:])
		if err != nil {
			log.Fatal("reading input: ", err)
		}
		for _, e := range d.events[:n] {
			d.keyboard.Event(e)
		}
		if !d.keyboard.Typing {
			return d.keyboard.Next()
		}
		// Keep the game clock stopped while editing a code.
		if n > 0 {
			prompt(d.keyboard.Code)
			d.draw(f)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
