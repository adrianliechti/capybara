//go:build doom && doomweb

package main

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"runtime"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/guest/doom/input"
)

//go:embed web
var pages embed.FS

type webDisplay struct {
	input  chan input.State
	output chan *gameFrame
}

// The browser controls the clock by requesting the next frame. With
// no browser the engine stays put and uses no CPU.
func (d *webDisplay) exchange(f *gameFrame, _ bool) input.State {
	if f != nil {
		snapshot := *f
		d.output <- &snapshot
	}
	return <-d.input
}

func (d *webDisplay) frame(w http.ResponseWriter, r *http.Request) {
	var state input.State
	data := unsafe.Slice((*byte)(unsafe.Pointer(&state)), unsafe.Sizeof(state))
	if r.ContentLength != int64(len(data)) || r.Header.Get("Content-Type") != "application/octet-stream" {
		http.Error(w, "Expected a snapshot of the controls", http.StatusBadRequest)
		return
	}
	if _, err := io.ReadFull(r.Body, data); err != nil {
		http.Error(w, "Incomplete controls", http.StatusBadRequest)
		return
	}
	// The engine takes exactly one input before publishing its next frame.
	// Once accepted we must collect that frame even if the browser leaves.
	select {
	case <-r.Context().Done():
		return
	case d.input <- state:
	}
	frame := <-d.output
	pixels := unsafe.Slice((*byte)(unsafe.Pointer(frame)), unsafe.Sizeof(*frame))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Capybara-Arch", runtime.GOARCH)
	w.Header().Set("Content-Length", fmt.Sprint(len(pixels)))
	w.Write(pixels)
}

func openDisplay() frontend {
	d := &webDisplay{input: make(chan input.State), output: make(chan *gameFrame)}
	ln, err := net.Listen("tcp4", ":8182")
	if err != nil {
		log.Fatal(err)
	}
	files, err := fs.Sub(pages, "web")
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("POST /frame", d.frame)
	server := http.Server{
		Handler:        http.NewCrossOriginProtection().Handler(mux),
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   10 * time.Second,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 8 << 10,
	}
	go func() { log.Fatal(server.Serve(ln)) }()

	fmt.Println("DOOM ready on port 8182")
	return d
}
