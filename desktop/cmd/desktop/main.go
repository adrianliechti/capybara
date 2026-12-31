// Desktop is a Wayland compositor with a bar and a launcher.
//
//	desktop [-output drm,vnc] [-renderer auto] [-size 1280x800] [-keymap us] [program ...]
package main

import (
	"flag"
	"fmt"
	"image/png"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/desktop/compositor"
	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/output"
	"github.com/adrianliechti/capybara/desktop/render"
)

func main() {
	outputs := flag.String("output", "headless", "where to show it, a list of drm (the screen of the machine), vnc and headless; the first decides the size")
	renderer := flag.String("renderer", "auto", "software, gpu, or auto to take the GPU if there is one")
	size := flag.String("size", "1280x800", "pixels of a screen that has no size of its own")
	scale := flag.Int("scale", 0, "pixels per unit, 0 to choose by the size")
	layout := flag.String("keymap", "us", "us, gb, de, ch or fr")
	addr := flag.String("vnc", "127.0.0.1:5900", "address of the VNC server")
	password := flag.String("vnc-password-file", "", "file with the password, required beyond the own machine")
	socket := flag.String("socket", "", "path of the Wayland socket")
	stats := flag.Bool("stats", false, "log how long frames take")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("desktop: ")
	if err := run(*outputs, *renderer, *size, *scale, *layout, *addr, *password, *socket, *stats, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(outputs, renderer, size string, scale int, layout, addr, passwordFile, socket string, stats bool, program []string) error {
	var w, h int
	if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil || w < 320 || h < 240 {
		return fmt.Errorf("size %q", size)
	}
	keys, err := keymap.Load(layout)
	if err != nil {
		return err
	}
	// Devices can have events before there is a desktop to take them.
	ready := make(chan struct{})
	var s *compositor.Server
	handle := func(e any) {
		<-ready
		s.Handle(e)
	}
	var card *os.File
	opt := compositor.Options{Keymap: keys, Scale: scale, Socket: socket, Entries: compositor.Applications()}
	for _, name := range strings.Split(outputs, ",") {
		var screen output.Screen
		switch name {
		case "drm":
			d, err := output.NewDRM()
			if err != nil {
				if outputs == name {
					return err
				}
				log.Print(err) // the others have to do
				continue
			}
			in := output.NewInput(handle)
			defer in.Close()
			sw, sh := d.Size()
			log.Printf("display with %d by %d pixels, %d input devices", sw, sh, in.Count())
			screen, card = d, d.Card()
		case "headless":
			screen = &output.Headless{W: w, H: h}
		case "vnc":
			password := ""
			if passwordFile != "" {
				data, err := os.ReadFile(passwordFile)
				if err != nil {
					return err
				}
				password = strings.TrimSpace(string(data))
			}
			if password == "" && !strings.HasPrefix(addr, "127.0.0.1:") && !strings.HasPrefix(addr, "localhost:") {
				return fmt.Errorf("-vnc %s needs a password", addr)
			}
			v, err := output.NewVNC(addr, password, w, h, keys, handle)
			if err != nil {
				return err
			}
			if len(opt.Screens) > 0 {
				v.Follow()
			}
			log.Printf("VNC at %v", v.Addr())
			screen = v
		default:
			return fmt.Errorf("unknown output %q", name)
		}
		defer screen.Close()
		opt.Screens = append(opt.Screens, screen)
	}
	if len(opt.Screens) == 0 {
		return fmt.Errorf("no screen")
	}
	if stats {
		opt.Stats = func(f compositor.Stats) {
			log.Printf("frame: drawn in %v, shown in %v, %d pixels", f.Draw.Round(time.Microsecond), f.Show.Round(time.Microsecond), f.Pixels)
		}
	}
	switch renderer {
	case "software":
	case "auto", "gpu":
		g, err := render.OpenGPU(card)
		if err == nil {
			defer g.Close()
			opt.Renderer = g
			log.Printf("drawn by the GPU with %s", g.Name())
		} else if renderer == "gpu" {
			return err
		}
	default:
		return fmt.Errorf("unknown renderer %q", renderer)
	}
	if s, err = compositor.New(opt); err != nil {
		return err
	}
	close(ready)
	log.Printf("WAYLAND_DISPLAY=%s", s.Socket())
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1)
	go func() {
		for sig := range signals {
			if sig != syscall.SIGUSR1 {
				s.Close()
				return
			}
			// A picture of the screen, for bug reports.
			if f, err := os.Create("/tmp/desktop.png"); err == nil {
				png.Encode(f, s.Picture())
				f.Close()
				log.Printf("wrote %s", f.Name())
			}
		}
	}()
	if len(program) > 0 {
		s.Start(compositor.Entry{Name: program[0], Exec: program})
	}
	return s.Run()
}
