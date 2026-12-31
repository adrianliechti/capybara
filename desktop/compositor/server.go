// Package compositor is a Wayland compositor. Programs connect to its socket
// and get windows, a pointer and a keyboard. It draws the frames of the
// windows, a bar and a launcher itself.
//
// One lock covers all state: every client has a goroutine that takes it for
// each request, and Run draws under it.
package compositor

import (
	"errors"
	"fmt"
	"image"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/output"
	"github.com/adrianliechti/capybara/desktop/render"
)

// Options are the settings of a desktop.
type Options struct {
	Screens  []output.Screen // the first one decides the size
	Renderer render.Renderer // nil for software
	Keymap   *keymap.Keymap
	Scale    int    // pixels per unit of length, 0 to choose
	Socket   string // a path, or empty for the next free name in XDG_RUNTIME_DIR
	Env      []string
	Entries  []Entry // of the launcher
	Stats    func(Stats)
}

// Stats is about one drawn frame.
type Stats struct {
	Draw, Show time.Duration
	Pixels     int
}

// Server is a running desktop.
type Server struct {
	opt      Options
	renderer render.Renderer
	listener *net.UnixListener
	start    time.Time

	mu     sync.Mutex
	wake   *sync.Cond
	dirty  bool
	resize bool
	closed bool
	asked  []chan *canvas.Image // for a picture

	w, h  int // the screen in units
	scale int

	clients map[*client]bool
	serial  uint32
	damage  render.Damage
	quads   []render.Quad
	waiting []*callback // for the next frame

	windows []*window // from the bottom to the top
	seat    seat
	shell   shell
	clip    clipboard
}

// New listens for programs.
func New(opt Options) (*Server, error) {
	if len(opt.Screens) == 0 {
		return nil, errors.New("a desktop needs a screen")
	}
	if opt.Keymap == nil {
		var err error
		if opt.Keymap, err = keymap.Load("us"); err != nil {
			return nil, err
		}
	}
	s := &Server{opt: opt, renderer: opt.Renderer, start: time.Now(), clients: map[*client]bool{}, dirty: true}
	if s.renderer == nil {
		s.renderer = &render.Software{}
	}
	s.wake = sync.NewCond(&s.mu)
	if err := s.layout(); err != nil {
		return nil, err
	}
	if err := s.seat.init(s); err != nil {
		return nil, err
	}
	s.shell.init(s)
	if err := s.listen(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) listen() error {
	path := s.opt.Socket
	if path == "" {
		dir := os.Getenv("XDG_RUNTIME_DIR")
		if dir == "" {
			dir = os.TempDir()
		}
		for i := range 32 {
			p := filepath.Join(dir, fmt.Sprintf("wayland-%d", i))
			if c, err := net.Dial("unix", p); err == nil {
				c.Close()
				continue
			}
			path = p
			break
		}
	}
	os.Remove(path)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	s.listener, s.opt.Socket = l, path
	return nil
}

// Socket returns the value of WAYLAND_DISPLAY.
func (s *Server) Socket() string { return s.opt.Socket }

// layout takes the size of the first screen.
func (s *Server) layout() error {
	w, h := s.opt.Screens[0].Size()
	s.scale = s.opt.Scale
	if s.scale <= 0 {
		s.scale = 1
		if h >= 1800 {
			s.scale = 2
		}
	}
	s.w, s.h = w/s.scale, h/s.scale
	s.damage.Reset()
	return s.renderer.Resize(w, h)
}

// Run serves programs and draws until Close.
func (s *Server) Run() error {
	go func() {
		for {
			c, err := s.listener.AcceptUnix()
			if err != nil {
				return
			}
			go s.serve(c)
		}
	}()
	go s.shell.clock()
	const interval = time.Second / 60
	for {
		begin := time.Now()
		s.mu.Lock()
		for !s.dirty && !s.closed {
			s.wake.Wait()
			begin = time.Now()
		}
		if s.closed {
			s.mu.Unlock()
			return nil
		}
		s.dirty = false
		if s.resize {
			s.resize = false
			if err := s.layout(); err != nil {
				s.mu.Unlock()
				return err
			}
			s.arrange()
		}
		s.quads = s.scene(s.quads[:0])
		w, h := s.w*s.scale, s.h*s.scale
		changed := s.damage.Next(s.quads, image.Rect(0, 0, w, h))
		var err error
		if len(changed) > 0 {
			err = s.renderer.Draw(s.quads, changed)
		}
		callbacks, asked := s.waiting, s.asked
		s.waiting, s.asked = nil, nil
		s.mu.Unlock()
		if err != nil {
			return err
		}
		drawn := time.Now()
		paced := false
		if len(changed) > 0 {
			// The others first: they only take a copy.
			for i := len(s.opt.Screens) - 1; i >= 0; i-- {
				if paced, err = s.show(s.opt.Screens[i], changed); err != nil {
					return err
				}
			}
			if s.opt.Stats != nil {
				n := 0
				for _, r := range changed {
					n += r.Dx() * r.Dy()
				}
				s.opt.Stats(Stats{drawn.Sub(begin), time.Since(drawn), n})
			}
		}
		for _, c := range asked {
			m := s.renderer.Pixels()
			all := canvas.New(m.W, m.H)
			all.Copy(image.Point{}, m, m.Bounds())
			c <- all
		}
		if !paced {
			time.Sleep(interval - time.Since(begin))
		}
		s.mu.Lock()
		now := s.now()
		for _, cb := range callbacks {
			cb.done(now)
		}
		s.mu.Unlock()
	}
}

// show gives a screen the picture where it is, or else in memory.
func (s *Server) show(screen output.Screen, changed []image.Rectangle) (bool, error) {
	if d, ok := screen.(output.Direct); ok {
		if b := s.renderer.Buffer(); b != nil {
			paced, err := d.ShowBuffer(b)
			if !errors.Is(err, errors.ErrUnsupported) {
				return paced, err
			}
		}
	}
	return screen.Show(s.renderer.Pixels(), changed)
}

// Picture returns what is on the screen, while the desktop runs.
func (s *Server) Picture() *canvas.Image {
	c := make(chan *canvas.Image, 1)
	s.mu.Lock()
	s.asked = append(s.asked, c)
	s.change()
	s.mu.Unlock()
	return <-c
}

// Close ends the desktop and its programs.
func (s *Server) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.listener.Close()
	for c := range s.clients {
		c.conn.Close()
	}
	s.wake.Broadcast()
}

// change asks for a new frame.
func (s *Server) change() {
	s.dirty = true
	s.wake.Signal()
}

// now is the time of events, in milliseconds.
func (s *Server) now() uint32 { return uint32(time.Since(s.start).Milliseconds()) }

func (s *Server) next() uint32 {
	s.serial++
	return s.serial
}

// Handle takes an event of an input device.
func (s *Server) Handle(event any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch e := event.(type) {
	case output.Key:
		s.seat.key(e.Code, e.Down)
	case output.Move:
		s.seat.move(e.X*float64(s.w), e.Y*float64(s.h))
	case output.Shift:
		s.seat.move(s.seat.x+e.X/float64(s.scale), s.seat.y+e.Y/float64(s.scale))
	case output.Button:
		s.seat.button(e.Code, e.Down)
	case output.Scroll:
		s.seat.scroll(e.X, e.Y)
	case output.Resized:
		s.resize = true
	}
	s.change()
}

func (s *Server) logf(format string, args ...any) { log.Printf(format, args...) }
