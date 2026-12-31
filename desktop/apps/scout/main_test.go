package main

import (
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/desktop/canvas"
	"github.com/adrianliechti/capybara/desktop/render"
	"github.com/adrianliechti/capybara/desktop/window"
	"github.com/adrianliechti/scout/browser"
	"github.com/adrianliechti/scout/devtools"
	"github.com/adrianliechti/scout/internal/engine"
)

// shown is a view without a window.
type shown struct{ *page }

func (shown) ShowLocation(engine.Location)       {}
func (shown) ShowHover(cursor, link string)      {}
func (shown) OpenTab(browser.WindowOpenEvent)    {}
func (shown) ShowContextMenu(engine.ContextMenu) {}
func (shown) SetClipboard(browser.ClipboardItem) {}
func (shown) DevToolsMessages([]byte)            {}
func (shown) ShowHighlight(*devtools.Highlight)  {}
func (shown) ShowInspectMode(bool)               {}

// A drag selects text, and the page shows it. The text is in two elements,
// because Scout 0.3.6 copies a selection in a single text without showing it.
func TestSelect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><body style="margin:0;background:#fff;font:20px/40px Arial">select <b>this</b> text`)
	}))
	defer server.Close()
	b := browser.New(browser.Options{})
	defer b.Close()
	const width, height = 400, 300
	v := &view{page: newPage(func() {}), zoom: 1, full: true}
	v.bar.init(v)
	v.tab = engine.NewTab(b, shown{v.page}, browser.Window{Width: width, Height: height}, width, height, 1, false, server.URL)
	defer v.tab.Close()

	// count waits for many pixels that look like that.
	count := func(what string, like func(r, g, b int) bool) {
		t.Helper()
		m := canvas.New(width, height)
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			render.Paint(m, v.quads(nil, m.Bounds()), []image.Rectangle{m.Bounds()})
			n := 0
			for _, p := range m.Pix {
				if like(int(p>>16&255), int(p>>8&255), int(p&255)) {
					n++
				}
			}
			if n > 100 {
				return
			}
		}
		t.Fatalf("no %s", what)
	}
	count("text", func(r, g, b int) bool { return r+g+b < 100 })
	at := func(kind window.Kind, x float64) {
		v.pointer(window.Pointer{Kind: kind, X: x, Y: 20, Button: window.Left, Clicks: 1})
		// The engine only keeps the last move, and lets it pass a press that
		// still waits.
		time.Sleep(50 * time.Millisecond)
	}
	at(window.Move, 2)
	at(window.Press, 2)
	at(window.Move, 60)
	at(window.Move, 120)
	at(window.Release, 120)
	count("selection", func(r, g, b int) bool { return b > r+40 })
}
