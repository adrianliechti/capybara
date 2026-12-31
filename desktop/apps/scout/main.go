// Scout is the browser github.com/adrianliechti/scout in windows of the
// desktop:
//
//	scout [address ...]
package main

import (
	"flag"
	"image"
	"log"
	"os"
	"path/filepath"
	"runtime"

	_ "golang.org/x/crypto/x509roots/fallback" // where the system has none

	"github.com/adrianliechti/scout/browser"
	"github.com/adrianliechti/scout/internal/engine"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/window"
)

func main() {
	private := flag.Bool("private", false, "keep nothing")
	flag.Parse()
	log.SetFlags(0)
	log.SetPrefix("scout: ")
	app, err := window.Connect()
	if err != nil {
		log.Fatal(err)
	}
	opt := browser.Options{
		Cache: browser.MemoryCache(), CacheSize: 64 << 20, LoadImages: true, LoadFonts: true,
		Device: &browser.Device{Cores: runtime.NumCPU(), Architecture: architecture()},
	}
	if base, err := os.UserConfigDir(); err == nil && !*private {
		if fs, err := browser.DirCache(filepath.Join(base, "Scout", "Default", "Storage")); err == nil {
			opt.Storage = fs
		} else {
			log.Print(err)
		}
	}
	b := &windows{app: app, browser: browser.New(opt)}
	defer b.browser.Close()
	pages := flag.Args()
	if len(pages) == 0 {
		pages = []string{""}
	}
	for _, url := range pages {
		b.open(browser.WindowOpenEvent{URL: url})
	}
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

func architecture() string {
	if runtime.GOARCH == "arm64" {
		return "arm"
	}
	return "x86"
}

type windows struct {
	app     *window.App
	browser *browser.Browser
}

// view is a window with one page and a toolbar.
type view struct {
	*page
	b      *windows
	w      *window.Window
	tab    *engine.Tab
	zoom   float64
	damage render.Damage
	bar    toolbar
	link   string // under the pointer
	held   int    // buttons, as the engine wants them
	full   bool
}

func (b *windows) open(e browser.WindowOpenEvent) {
	v := &view{b: b, zoom: 1}
	v.w = b.app.NewWindow(window.Options{Title: "Scout", ID: "scout", Width: 1000, Height: 660, MinWidth: 320, MinHeight: 200})
	v.page = newPage(func() { b.app.Post(v.w.Redraw) })
	v.bar.init(v)
	v.w.OnDraw = v.draw
	v.w.OnResize = v.resize
	v.w.OnKey = v.key
	v.w.OnPointer = v.pointer
	v.w.OnFocus = func(bool) { v.w.Redraw() }
	v.w.OnClose = func() bool { v.tab.Close(); return true }
	w, h, scale := v.size()
	v.tab = engine.NewTabFrom(b.browser, v, v.geometry(), w, h, scale, true, e.URL, e.Origin, e.Sandbox)
	v.bar.focus = e.URL == ""
}

// size is that of the page, in CSS pixels, and the pixels of each.
func (v *view) size() (w, h, scale float64) {
	ww, wh, s := v.w.Size()
	return float64(ww) / v.zoom, float64(max(wh-v.top(), 1)) / v.zoom, float64(s) * v.zoom
}

// top is the height of the toolbar.
func (v *view) top() int {
	if v.full {
		return 0
	}
	return barHeight
}

func (v *view) geometry() browser.Window {
	w, h, _ := v.w.Size()
	return browser.Window{Width: w, Height: h, Screen: browser.Screen{Width: w, Height: h}}
}

func (v *view) resize() {
	v.damage.Reset()
	v.tab.SetWindow(v.geometry())
	v.tab.Resize(v.size())
}

func (v *view) draw(m *canvas.Image) []image.Rectangle {
	_, _, s := v.w.Size()
	top := v.top() * s
	list := v.quads(nil, image.Rect(0, top, m.W, m.H))
	if from, to, ok := v.page.bar(); ok {
		h := float64(m.H - top)
		list = append(list, render.Quad{Color: canvas.RGB(0x808080).Alpha(140),
			At: image.Rect(m.W-7*s, top+int(from*h)+2*s, m.W-3*s, top+int(to*h)-2*s)})
	}
	if v.link != "" {
		t := v.bar.caption(v.link, m.W*2/3, s)
		list = append(list, render.Plain(t, image.Pt(0, m.H-t.Image.H)))
	}
	if top > 0 {
		list = append(list, render.Plain(v.bar.draw(m.W, s), image.Point{}))
	}
	changed := v.damage.Next(list, m.Bounds())
	render.Paint(m, list, changed)
	if changed == nil {
		changed = []image.Rectangle{}
	}
	return changed
}

// post runs something for the engine, which calls from its own goroutines.
func (v *view) post(f func()) {
	v.b.app.Post(func() {
		f()
		v.w.Redraw()
	})
}

func (v *view) ShowLocation(l engine.Location) {
	v.post(func() {
		v.bar.location(l)
		title := l.Title
		if title == "" {
			title = "Scout"
		}
		v.w.SetTitle(title)
	})
}

func (v *view) ShowHover(cursor, link string) {
	v.post(func() {
		v.link = link
		v.bar.pageCursor = cursors[cursor]
		if cursor == "none" {
			v.bar.pageCursor = window.Hidden
		} else if v.bar.pageCursor == 0 {
			v.bar.pageCursor = window.Arrow
		}
		if !v.bar.over {
			v.w.SetCursor(v.bar.pageCursor)
		}
	})
}

var cursors = map[string]window.Cursor{
	"pointer": window.Hand, "text": window.Text, "crosshair": window.Cross, "wait": window.Wait, "grab": window.Grab, "grabbing": window.Grabbed,
	"ew-resize": window.EastWest, "col-resize": window.EastWest, "ns-resize": window.NorthSouth, "row-resize": window.NorthSouth,
	"not-allowed": window.Denied,
}

func (v *view) OpenTab(e browser.WindowOpenEvent) { v.b.app.Post(func() { v.b.open(e) }) }

func (v *view) SetClipboard(item browser.ClipboardItem) {
	if text, ok := item["text/plain"]; ok {
		s := string(text)
		v.b.app.Post(func() { v.b.app.Copy(s) })
	}
}

func modifiers(m window.Mods) (k int) {
	for _, p := range [...]struct {
		w window.Mods
		v int
	}{{window.Alt, 1}, {window.Ctrl, 2}, {window.Super, 4}, {window.Shift, 8}} {
		if m&p.w != 0 {
			k |= p.v
		}
	}
	return k
}

func (v *view) pointer(p window.Pointer) {
	top := float64(v.top())
	if v.bar.pointer(p) {
		return
	}
	x, y := p.X/v.zoom, (p.Y-top)/v.zoom
	mask := map[int]int{window.Left: 1, window.Right: 2, window.Middle: 4}[p.Button]
	number := map[int]int{window.Left: 0, window.Right: 2, window.Middle: 1}[p.Button]
	switch p.Kind {
	case window.Move:
		v.tab.MouseMove(x, y, v.held)
	case window.Leave:
		v.tab.MouseMove(-1, -1, 0)
	case window.Press:
		v.held |= mask
		v.tab.MouseMove(x, y, v.held)
		v.tab.MouseDown(x, y, number, p.Clicks, modifiers(p.Mods))
	case window.Release:
		v.held &^= mask
		v.tab.MouseUp(x, y, number, p.Clicks, modifiers(p.Mods))
	case window.Scroll:
		const speed = 100.0 / 15 // CSS pixels of a notch
		dx, dy := p.ScrollX*speed/v.zoom, p.ScrollY*speed/v.zoom
		if p.Mods&window.Shift != 0 {
			dx, dy = dy, dx
		}
		v.page.scroll(x, y, dx, dy, v.tab)
	}
}

func (v *view) setZoom(z float64) {
	v.zoom = max(0.3, min(z, 4))
	v.resize()
	v.w.Redraw()
}

func (v *view) key(k window.Key) {
	mods := k.Mods & (window.Ctrl | window.Alt | window.Shift | window.Super)
	if k.Down {
		name := k.Name
		if len(name) == 1 && name[0] >= 'A' && name[0] <= 'Z' {
			name = string(name[0] | 0x20)
		}
		done := true
		switch {
		case mods == window.Ctrl && name == "l", name == "F6":
			v.bar.edit()
		case mods == window.Ctrl && (name == "t" || name == "n"):
			v.b.open(browser.WindowOpenEvent{})
		case mods == window.Ctrl && name == "w":
			v.tab.Close()
			v.w.Close()
			return
		case mods == window.Ctrl && name == "r", mods == 0 && name == "F5":
			v.tab.Reload()
		case mods == window.Alt && name == "ArrowLeft":
			v.tab.Back()
		case mods == window.Alt && name == "ArrowRight":
			v.tab.Forward()
		case mods&window.Ctrl != 0 && (name == "+" || name == "="):
			v.setZoom(v.zoom * 1.1)
		case mods == window.Ctrl && name == "-":
			v.setZoom(v.zoom / 1.1)
		case mods == window.Ctrl && name == "0":
			v.setZoom(1)
		default:
			done = false
		}
		if done {
			v.w.Redraw()
			return
		}
	}
	if v.bar.focus {
		if k.Down {
			v.bar.key(k)
			v.w.Redraw()
		}
		return
	}
	if k.Down && k.Text != "" && k.Text != k.Name {
		v.tab.InsertText(k.Text) // of a dead key
		return
	}
	e := browser.KeyInit{Key: k.Name, Code: k.Code, KeyCode: keyCode(k), Text: k.Text, Modifiers: modifiers(k.Mods), Repeat: k.Repeat}
	if k.Name == "Enter" && k.Down {
		e.Text = "\r"
	}
	v.tab.Key(k.Down, e)
	if k.Down && mods == window.Ctrl && (k.Name == "v" || k.Name == "V") {
		v.b.app.Paste(func(text string) {
			v.tab.Paste(func() browser.ClipboardItem { return browser.ClipboardItem{"text/plain": []byte(text)} })
		})
	}
}

// keyCode is the old number of a key, which many pages still ask for.
func keyCode(k window.Key) int {
	if n, ok := keyCodes[k.Name]; ok {
		return n
	}
	if len(k.Code) == 4 && k.Code[:3] == "Key" {
		return int(k.Code[3])
	}
	if len(k.Code) == 6 && k.Code[:5] == "Digit" {
		return int(k.Code[5])
	}
	if n, ok := keyCodes[k.Code]; ok {
		return n
	}
	return 0
}

var keyCodes = map[string]int{
	"Backspace": 8, "Tab": 9, "Enter": 13, "Shift": 16, "Control": 17, "Alt": 18, "Pause": 19, "CapsLock": 20, "Escape": 27, " ": 32,
	"PageUp": 33, "PageDown": 34, "End": 35, "Home": 36, "ArrowLeft": 37, "ArrowUp": 38, "ArrowRight": 39, "ArrowDown": 40, "Insert": 45, "Delete": 46,
	"Meta": 91, "F1": 112, "F2": 113, "F3": 114, "F4": 115, "F5": 116, "F6": 117, "F7": 118, "F8": 119, "F9": 120, "F10": 121, "F11": 122, "F12": 123,
	"Semicolon": 186, "Equal": 187, "Comma": 188, "Minus": 189, "Period": 190, "Slash": 191, "Backquote": 192, "BracketLeft": 219, "Backslash": 220, "BracketRight": 221, "Quote": 222,
}
