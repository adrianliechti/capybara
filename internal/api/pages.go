package api

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// "make web" fills the folder, with all but the pictures compressed.
//
//go:embed all:dist
var dist embed.FS

type page struct {
	data      []byte
	packed    bool // with gzip
	kind, tag string
}

func pages() map[string]page {
	list := map[string]page{}
	fs.WalkDir(dist, "dist", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return err
		}
		data, err := dist.ReadFile(name)
		sum := sha256.Sum256(data)
		at, packed := strings.CutSuffix(strings.TrimPrefix(name, "dist"), ".gz")
		kind := map[string]string{
			".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
			".js": "text/javascript; charset=utf-8", ".svg": "image/svg+xml", ".webp": "image/webp",
		}[path.Ext(at)]
		if at == "/index.html" {
			at = "/"
		}
		list[at] = page{data, packed, kind, `"` + hex.EncodeToString(sum[:8]) + `"`}
		return err
	})
	return list
}

func (p *page) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-cache") // but it can ask if it is still the same
	h.Set("ETag", p.tag)
	h.Set("Content-Type", p.kind)
	h.Set("Vary", "Accept-Encoding")
	if r.Header.Get("If-None-Match") == p.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if !p.packed {
		w.Write(p.data)
		return
	}
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		w.Write(p.data)
		return
	}
	h.Del("ETag") // which is that of the compressed page
	if z, err := gzip.NewReader(bytes.NewReader(p.data)); err == nil {
		io.Copy(w, z)
	}
}
