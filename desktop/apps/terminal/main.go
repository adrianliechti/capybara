// Terminal is github.com/adrianliechti/terminal in a window of the desktop:
//
//	terminal [program [argument ...]]
package main

import (
	"context"
	"encoding/json"
	"flag"
	"image"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/adrianliechti/terminal/config"
	"github.com/adrianliechti/terminal/pane"
	"github.com/adrianliechti/terminal/pty"
	"github.com/adrianliechti/terminal/render"
	"github.com/adrianliechti/terminal/vt"

	"github.com/adrianliechti/capybara/desktop/canvas"
	quads "github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/window"
)

// theme is the console of Capybara.
var theme = vt.Theme{
	Foreground: vt.RGB{R: 0xf5, G: 0xf4, B: 0xed}, Background: vt.RGB{R: 0x23, G: 0x26, B: 0x2b},
	Cursor: vt.RGB{R: 0xff, G: 0xcc, B: 0x25}, CursorText: vt.RGB{R: 0x23, G: 0x26, B: 0x2b},
	Selection: vt.RGB{R: 0x4a, G: 0x50, B: 0x5a},
}

func main() {
	size := flag.Float64("size", 14, "size of the text")
	family := flag.String("font", "Cascadia Mono", "font")
	dir := flag.String("dir", "", "where the program starts")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("terminal: ")
	theme.Palette = config.Builtin()[0].Theme().Palette
	if err := run(*size, *family, *dir, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(size float64, family, dir string, args []string) error {
	app, err := window.Connect()
	if err != nil {
		return err
	}
	w := app.NewWindow(window.Options{Title: "Terminal", ID: "terminal", Width: 760, Height: 480, MinWidth: 160, MinHeight: 80})
	v := &view{app: app, w: w, textures: map[uint64]*quads.Texture{}}

	c := pane.Config{
		Font: render.FontOptions{Family: family, Size: size, Ligatures: true}, Theme: theme, Padding: 8,
		Blink: true, Scrollbar: true, Scrollback: 10_000, SnapOnInput: true, TrimBlock: true, TrimPaste: true,
		WordDelimiters: ` /\()"'-.,:;<>~!@#$%^&*|+=[]{}?│`, RightClick: "paste", Scroll: 1, ClipboardWrite: true,
	}
	command := pty.Command{Line: shell(), Dir: dir, Name: "Capybara"}
	if len(args) > 0 {
		command.Line, command.Args = args[0], args[1:]
	}
	done := false
	p, err := pane.New(pane.Options{
		Config: c, Command: command, Cols: 80, Rows: 24,
		Surface: func(string) (pane.Surface, error) { return v, nil },
		Copy:    func(text string) error { app.Post(func() { app.Copy(text) }); return nil },
		Paste: func() (string, error) {
			text := make(chan string, 1)
			app.Post(func() { app.Paste(func(s string) { text <- s }) })
			select {
			case s := <-text:
				return s, nil
			case <-time.After(5 * time.Second):
				return "", os.ErrDeadlineExceeded
			}
		},
		Ended: func(int) { app.Post(func() { done = true; w.Close() }) },
	})
	if err != nil {
		return err
	}
	defer func() {
		if !done {
			p.Close()
			time.Sleep(50 * time.Millisecond) // for the hangup
		}
	}()
	page, err := connect(p)
	if err != nil {
		return err
	}
	v.input(page)
	go page.read(func(e map[string]any) {
		switch e["type"] {
		case "state":
			title, _ := e["title"].(string)
			cursor, _ := e["cursor"].(string)
			app.Post(func() {
				if title == "" {
					title = "Terminal"
				}
				if title != v.title {
					v.title = title
					w.SetTitle(title)
				}
				w.SetCursor(map[string]window.Cursor{"text": window.Text, "pointer": window.Hand}[cursor])
				if cursor == "default" {
					w.SetCursor(window.Arrow)
				}
			})
		}
	})
	return app.Run()
}

func shell() string {
	for _, s := range []string{os.Getenv("SHELL"), "/bin/zsh", "/bin/bash", "/bin/sh"} {
		if s == "" {
			continue
		}
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	return "sh"
}

// page is the client of a pane. It is made for one in a web view, so its end
// of the connection is a WebSocket; here it never leaves the process.
type page struct {
	conn  *websocket.Conn
	mu    sync.Mutex
	queue []any
	wake  chan struct{}
}

func connect(p *pane.Pane) (*page, error) {
	near, far := net.Pipe()
	go http.Serve(&single{conn: far}, p)
	client := &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return near, nil }}}
	conn, _, err := websocket.Dial(context.Background(), "ws://pane/", &websocket.DialOptions{HTTPClient: client})
	if err != nil {
		return nil, err
	}
	conn.SetReadLimit(64 << 20)
	g := &page{conn: conn, wake: make(chan struct{}, 1)}
	go g.write()
	return g, nil
}

// single is a listener with one connection.
type single struct {
	conn net.Conn
	once bool
}

func (l *single) Accept() (net.Conn, error) {
	if l.once {
		select {}
	}
	l.once = true
	return l.conn, nil
}

func (l *single) Close() error   { return nil }
func (l *single) Addr() net.Addr { return l.conn.LocalAddr() }

func (g *page) send(m map[string]any) {
	g.mu.Lock()
	g.queue = append(g.queue, m)
	g.mu.Unlock()
	select {
	case g.wake <- struct{}{}:
	default:
	}
}

func (g *page) write() {
	for range g.wake {
		g.mu.Lock()
		list := g.queue
		g.queue = nil
		g.mu.Unlock()
		for _, m := range list {
			data, _ := json.Marshal(m)
			if g.conn.Write(context.Background(), websocket.MessageText, data) != nil {
				return
			}
		}
	}
}

func (g *page) read(f func(map[string]any)) {
	for {
		_, data, err := g.conn.Read(context.Background())
		if err != nil {
			return
		}
		var e map[string]any
		if json.Unmarshal(data, &e) == nil {
			f(e)
		}
	}
}

// view shows the pictures of the pane.
type view struct {
	app   *window.App
	w     *window.Window
	title string
	held  int

	mu       sync.Mutex
	layers   []render.Layer
	textures map[uint64]*quads.Texture
	damage   quads.Damage
}

func (v *view) Close() {}

func (v *view) Present(_ image.Rectangle, layers []render.Layer) error {
	v.mu.Lock()
	v.layers = append(v.layers[:0:0], layers...)
	v.mu.Unlock()
	v.app.Post(v.w.Redraw)
	return nil
}

func (v *view) draw(m *canvas.Image) []image.Rectangle {
	v.mu.Lock()
	layers := v.layers
	v.mu.Unlock()
	list := []quads.Quad{{Color: canvas.RGB(0x23262b), At: m.Bounds()}}
	used := make(map[uint64]*quads.Texture, len(layers))
	for _, l := range layers {
		t := v.textures[l.ID]
		if t == nil {
			t = quads.FromRGBA(l.Image)
		}
		used[l.ID] = t
		q := quads.Plain(t, l.Bounds.Min)
		q.At = l.Bounds
		list = append(list, q)
	}
	v.textures = used
	changed := v.damage.Next(list, m.Bounds())
	quads.Paint(m, list, changed)
	if changed == nil {
		changed = []image.Rectangle{}
	}
	return changed
}

// input passes on what the user does.
func (v *view) input(g *page) {
	size := func() {
		w, h, scale := v.w.Size()
		g.send(map[string]any{"type": "size", "x": 0, "y": 0, "width": w, "height": h, "ratio": scale, "visible": true, "focused": v.w.Focused()})
	}
	size()
	v.w.OnDraw = v.draw
	v.w.OnResize = func() {
		v.damage.Reset()
		size()
	}
	v.w.OnFocus = func(bool) { size() }
	mods := func(m window.Mods) (k vt.Mods) {
		for _, p := range [...]struct {
			w window.Mods
			v vt.Mods
		}{{window.Shift, vt.ModShift}, {window.Alt, vt.ModAlt}, {window.Ctrl, vt.ModCtrl}, {window.Super, vt.ModSuper}, {window.CapsLock, vt.ModCapsLock}, {window.NumLock, vt.ModNumLock}} {
			if m&p.w != 0 {
				k |= p.v
			}
		}
		return k
	}
	v.w.OnKey = func(k window.Key) {
		const both = window.Ctrl | window.Shift
		if k.Down && k.Mods&(both|window.Alt) == both {
			switch strings.ToLower(k.Name) {
			case "c":
				g.send(map[string]any{"type": "command", "name": "copy"})
				return
			case "v":
				v.app.Paste(func(text string) { g.send(map[string]any{"type": "paste", "text": text, "confirmed": true}) })
				return
			}
		}
		if k.Name == "Dead" {
			return
		}
		if k.Down && k.Text != "" && k.Text != k.Name {
			g.send(map[string]any{"type": "text", "text": k.Text}) // of a dead key
			return
		}
		action := "up"
		if k.Repeat {
			action = "repeat"
		} else if k.Down {
			action = "down"
		}
		m := map[string]any{"type": "key", "key": k.Name, "code": k.Code, "mods": mods(k.Mods), "altGraph": k.Mods&window.AltGr != 0, "action": action}
		if k.Unshifted != 0 {
			m["base"] = string(k.Unshifted)
		}
		g.send(m)
	}
	v.w.OnPointer = func(p window.Pointer) {
		m := map[string]any{"type": "mouse", "mx": p.X, "my": p.Y, "mods": mods(p.Mods), "button": -1, "clicks": p.Clicks}
		button := map[int]int{window.Left: 0, window.Middle: 1, window.Right: 2}
		switch p.Kind {
		case window.Move:
			m["action"] = "move"
			if p.Held {
				m["button"] = v.held
			}
		case window.Press:
			v.held = button[p.Button]
			m["action"], m["button"] = "down", v.held
		case window.Release:
			m["action"], m["button"] = "up", button[p.Button]
		case window.Leave:
			m["action"] = "leave"
		case window.Scroll:
			m["type"], m["dx"], m["dy"], m["lines"] = "wheel", p.ScrollX/5, p.ScrollY/5, true
		}
		g.send(m)
	}
}
