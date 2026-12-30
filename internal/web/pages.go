package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// The page is plain HTML, CSS and JavaScript, so building Capybara needs no
// other tools.
//
//go:embed ui
var ui embed.FS

type page struct {
	data      []byte
	kind, tag string
}

func pages() map[string]page {
	list := map[string]page{}
	fs.WalkDir(ui, "ui", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := ui.ReadFile(name)
		sum := sha256.Sum256(data)
		kind := map[string]string{
			".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8", ".js": "text/javascript; charset=utf-8",
			".svg": "image/svg+xml", ".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8",
		}[path.Ext(name)]
		at := strings.TrimPrefix(name, "ui")
		if at == "/index.html" {
			at = "/"
		}
		list[at] = page{data, kind, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return err
	})
	return list
}

func (p *page) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-cache") // but it can ask if it is still the same
	h.Set("ETag", p.tag)
	h.Set("Content-Type", p.kind)
	if r.Header.Get("If-None-Match") == p.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(p.data)
}
