// Package window opens windows on a Wayland desktop, with a canvas to draw
// into. It needs no C library.
//
//	app, err := window.Connect()
//	w := app.NewWindow(window.Options{Title: "Hello", Width: 400, Height: 300})
//	w.OnDraw = func(m *canvas.Image) []image.Rectangle {
//		m.Fill(m.Bounds(), canvas.RGB(0x23262b))
//		return nil
//	}
//	err = app.Run()
//
// All functions of a window are called from Run, one after the other. Other
// goroutines use Post.
package window

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/adrianliechti/capybara/desktop/keymap"
	"github.com/adrianliechti/capybara/desktop/wire"
)

// App is a connection to the desktop.
type App struct {
	conn    *wire.Conn
	objects map[uint32]func(m *wire.Message)
	last    uint32
	free    []uint32
	globals map[string]global

	compositor, shm, base, seat uint32
	decorations, shapes         uint32
	pointer, keyboard, shape    uint32
	dataManager, dataDevice     uint32
	scale                       int

	windows map[uint32]*Window // by surface
	serial  uint32             // of the last input
	keys    keys
	mouse   mouse
	clip    clip

	mu     sync.Mutex
	posted []func()
	wake   chan struct{}
	quit   bool
	err    error
}

type global struct{ name, version uint32 }

// Connect finds the desktop as WAYLAND_DISPLAY says, or WAYLAND_SOCKET.
func Connect() (*App, error) {
	sock, err := dial()
	if err != nil {
		return nil, err
	}
	a := &App{
		conn: wire.NewConn(sock), objects: map[uint32]func(*wire.Message){}, last: 1, globals: map[string]global{},
		windows: map[uint32]*Window{}, wake: make(chan struct{}, 1), scale: 1,
	}
	a.objects[1] = func(m *wire.Message) {
		switch m.Op {
		case 0:
			object, code, text := m.Uint(), m.Uint(), m.String()
			a.fail(fmt.Errorf("wayland: object %d, error %d: %s", object, code, text))
		case 1:
			id := m.Uint()
			delete(a.objects, id)
			a.free = append(a.free, id)
		}
	}
	registry := a.new(func(m *wire.Message) {
		if m.Op == 0 {
			name, iface, version := m.Uint(), m.String(), m.Uint()
			a.globals[iface] = global{name, version}
		}
	})
	a.conn.Send(wire.New(1, 1).Uint(registry))
	if err := a.sync(); err != nil {
		return nil, err
	}
	bind := func(iface string, version uint32, f func(*wire.Message)) uint32 {
		g, ok := a.globals[iface]
		if !ok {
			return 0
		}
		id := a.new(f)
		a.conn.Send(wire.New(registry, 0).Uint(g.name).String(iface).Uint(min(version, g.version)).Uint(id))
		return id
	}
	a.compositor = bind("wl_compositor", 5, nil)
	a.shm = bind("wl_shm", 1, nil)
	a.base = bind("xdg_wm_base", 3, func(m *wire.Message) { a.conn.Send(wire.New(a.base, 3).Uint(m.Uint())) })
	if a.compositor == 0 || a.shm == 0 || a.base == 0 {
		return nil, errors.New("this desktop has no windows")
	}
	a.decorations = bind("zxdg_decoration_manager_v1", 1, nil)
	a.shapes = bind("wp_cursor_shape_manager_v1", 1, nil)
	bind("wl_output", 2, func(m *wire.Message) {
		if m.Op == 3 {
			a.setScale(int(m.Int()))
		}
	})
	a.dataManager = bind("wl_data_device_manager", 3, nil)
	a.seat = bind("wl_seat", 8, func(m *wire.Message) {
		if m.Op == 0 {
			a.capabilities(m.Uint())
		}
	})
	if a.seat != 0 && a.dataManager != 0 {
		a.dataDevice = a.new(a.clipEvent)
		a.conn.Send(wire.New(a.dataManager, 1).Uint(a.dataDevice).Uint(a.seat))
	}
	if err := a.sync(); err != nil {
		return nil, err
	}
	return a, nil
}

func dial() (*net.UnixConn, error) {
	if s := os.Getenv("WAYLAND_SOCKET"); s != "" {
		fd, err := strconv.Atoi(s)
		if err != nil {
			return nil, err
		}
		os.Unsetenv("WAYLAND_SOCKET")
		f := os.NewFile(uintptr(fd), "wayland")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			return nil, err
		}
		return c.(*net.UnixConn), nil
	}
	path := os.Getenv("WAYLAND_DISPLAY")
	if path == "" {
		path = "wayland-0"
	}
	if !strings.HasPrefix(path, "/") {
		path = filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), path)
	}
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
}

// new makes an object with a function for its events.
func (a *App) new(f func(*wire.Message)) uint32 {
	if f == nil {
		f = func(*wire.Message) {}
	}
	var id uint32
	if n := len(a.free); n > 0 {
		id, a.free = a.free[n-1], a.free[:n-1]
	} else {
		a.last++
		id = a.last
	}
	a.objects[id] = f
	return id
}

func (a *App) dispatch() error {
	m, err := a.conn.Read()
	if err != nil {
		if a.err != nil {
			return a.err
		}
		return err
	}
	a.event(m)
	return a.err
}

func (a *App) event(m *wire.Message) {
	if f := a.objects[m.Object]; f != nil {
		f(m)
	}
}

// sync waits until the desktop has answered everything.
func (a *App) sync() error {
	done := false
	a.conn.Send(wire.New(1, 0).Uint(a.new(func(*wire.Message) { done = true })))
	for !done {
		if err := a.dispatch(); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) fail(err error) {
	if a.err == nil {
		a.err = err
	}
}

// Post runs a function from Run, soon.
func (a *App) Post(f func()) {
	a.mu.Lock()
	a.posted = append(a.posted, f)
	a.mu.Unlock()
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

// Quit ends Run.
func (a *App) Quit() { a.quit = true }

// Run handles events until the last window is closed.
func (a *App) Run() error {
	messages, taken := make(chan *wire.Message), make(chan struct{})
	var readErr error
	go func() {
		defer close(messages)
		for {
			m, err := a.conn.Read()
			if err != nil {
				readErr = err
				return
			}
			messages <- m
			<-taken // its bytes and files belong to it
		}
	}()
	defer a.conn.Close()
	for !a.quit && a.err == nil && len(a.windows) > 0 {
		for _, w := range a.windows {
			w.show()
		}
		var timer <-chan time.Time
		if a.keys.repeating() {
			timer = time.After(time.Until(a.keys.next))
		}
		select {
		case m, ok := <-messages:
			if !ok {
				if a.err != nil {
					return a.err
				}
				return readErr
			}
			a.event(m)
			taken <- struct{}{}
		case <-a.wake:
			a.mu.Lock()
			list := a.posted
			a.posted = nil
			a.mu.Unlock()
			for _, f := range list {
				f()
			}
		case <-timer:
			a.repeat()
		}
	}
	return a.err
}

func (a *App) setScale(n int) {
	if n <= 0 || n == a.scale {
		return
	}
	a.scale = n
	for _, w := range a.windows {
		w.resized = true
		w.Redraw()
	}
}

func (a *App) capabilities(v uint32) {
	if v&1 != 0 && a.pointer == 0 {
		a.pointer = a.new(a.pointerEvent)
		a.conn.Send(wire.New(a.seat, 0).Uint(a.pointer))
		if a.shapes != 0 {
			a.shape = a.new(nil)
			a.conn.Send(wire.New(a.shapes, 1).Uint(a.shape).Uint(a.pointer))
		}
	}
	if v&2 != 0 && a.keyboard == 0 {
		a.keyboard = a.new(a.keyEvent)
		a.conn.Send(wire.New(a.seat, 1).Uint(a.keyboard))
	}
}

// clip is the clipboard.
type clip struct {
	text   string // what this program copied
	source uint32
	offer  uint32
	types  map[uint32][]string
}

const textType = "text/plain;charset=utf-8"

// Copy puts a text into the clipboard.
func (a *App) Copy(text string) {
	if a.dataDevice == 0 {
		return
	}
	id := uint32(0)
	id = a.new(func(m *wire.Message) {
		switch m.Op {
		case 1:
			_, fd := m.String(), m.FD()
			if fd < 0 {
				return
			}
			go func(text string) {
				f := os.NewFile(uintptr(fd), "clipboard")
				f.WriteString(text)
				f.Close()
			}(text)
		case 2:
			a.conn.Send(wire.New(id, 1))
			if a.clip.source == id {
				a.clip.source = 0
			}
		}
	})
	a.conn.Send(wire.New(a.dataManager, 0).Uint(id))
	for _, t := range []string{textType, "text/plain", "UTF8_STRING"} {
		a.conn.Send(wire.New(id, 0).String(t))
	}
	a.conn.Send(wire.New(a.dataDevice, 1).Uint(id).Uint(a.serial))
	a.clip.source, a.clip.text = id, text
}

// Paste reads the clipboard and calls f with its text, if it has one.
func (a *App) Paste(f func(text string)) {
	if a.clip.source != 0 {
		f(a.clip.text)
		return
	}
	kind := ""
	for _, t := range a.clip.types[a.clip.offer] {
		if t == textType || kind == "" && (t == "text/plain" || t == "UTF8_STRING" || t == "TEXT") {
			kind = t
		}
	}
	if kind == "" {
		return
	}
	var p [2]int
	if unix.Pipe2(p[:], unix.O_CLOEXEC) != nil {
		return
	}
	a.conn.Send(wire.New(a.clip.offer, 1).String(kind).FD(p[1]))
	unix.Close(p[1])
	go func() {
		file := os.NewFile(uintptr(p[0]), "clipboard")
		defer file.Close()
		var text strings.Builder
		b := make([]byte, 32<<10)
		for text.Len() < 64<<20 {
			n, err := file.Read(b)
			text.Write(b[:n])
			if err != nil {
				break
			}
		}
		a.Post(func() { f(text.String()) })
	}()
}

func (a *App) clipEvent(m *wire.Message) {
	switch m.Op {
	case 0: // data_offer
		id := m.Uint()
		if a.clip.types == nil {
			a.clip.types = map[uint32][]string{}
		}
		a.clip.types[id] = nil
		a.objects[id] = func(m *wire.Message) {
			if m.Op == 0 {
				a.clip.types[id] = append(a.clip.types[id], m.String())
			}
		}
	case 1: // enter: nothing is dropped here yet
		m.Uint()
		m.Uint()
		m.Uint()
		m.Uint()
		if id := m.Uint(); id != 0 {
			a.dropOffer(id)
		}
	case 5: // selection
		id := m.Uint()
		if a.clip.offer != 0 && a.clip.offer != id {
			a.dropOffer(a.clip.offer)
		}
		a.clip.offer = id
	}
}

func (a *App) dropOffer(id uint32) {
	a.conn.Send(wire.New(id, 2))
	delete(a.clip.types, id)
	delete(a.objects, id)
}

// keys is the state of the keyboard.
type keys struct {
	focus  *Window
	state  keymap.State
	mods   keymap.Mods
	dead   rune
	rate   time.Duration // between repeats, 0 for none
	delay  time.Duration
	again  int // the key that repeats
	next   time.Time
	loaded string
}

func (k *keys) repeating() bool { return k.again != 0 && k.focus != nil }
