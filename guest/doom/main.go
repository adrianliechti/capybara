//go:build doom

// DOOM runs in a single native Capybara process. The browser is its display,
// keyboard and mouse. Build this file with the C engine using make doom.
package main

/*
#cgo CFLAGS: -std=gnu11 -DNORMALUNIX -DLINUX -DSNDSRV
#cgo LDFLAGS: -lm
#include <stdlib.h>
#include "port.h"
*/
import "C"

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"runtime"
	"time"
	"unsafe"
)

//go:embed web
var pages embed.FS

var (
	input  = make(chan [C.sizeof_controls]byte)
	output = make(chan []byte)
	next   time.Time
)

// display hands the last completed frame to the browser and waits for
// input for the next one. With no browser the game stays put and uses no
// CPU. The engine also calls this during the wipe between levels.
//
//export display
func display(f *C.frame, keys *C.controls) {
	if f != nil {
		output <- C.GoBytes(unsafe.Pointer(f), C.sizeof_frame)
	}
	state := <-input
	copy(unsafe.Slice((*byte)(unsafe.Pointer(keys)), len(state)), state[:])
	const tick = time.Second / C.TICKS_PER_SECOND
	if time.Until(next) < -tick {
		next = time.Now()
	}
	time.Sleep(time.Until(next))
	next = next.Add(tick)
}

func frame(w http.ResponseWriter, r *http.Request) {
	var state [C.sizeof_controls]byte
	if r.ContentLength != int64(len(state)) || r.Header.Get("Content-Type") != "application/octet-stream" {
		http.Error(w, "Expected a snapshot of the controls", http.StatusBadRequest)
		return
	}
	if _, err := io.ReadFull(r.Body, state[:]); err != nil {
		http.Error(w, "Incomplete controls", http.StatusBadRequest)
		return
	}
	// The engine takes exactly one input before publishing its next frame.
	// Once accepted we must collect that frame even if the browser leaves.
	select {
	case <-r.Context().Done():
		return
	case input <- state:
	}
	pixels := <-output
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Capybara-Arch", runtime.GOARCH)
	w.Header().Set("Content-Length", fmt.Sprint(len(pixels)))
	w.Write(pixels)
}

func main() {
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
	mux.HandleFunc("POST /frame", frame)
	server := http.Server{
		Handler:        http.NewCrossOriginProtection().Handler(mux),
		ReadTimeout:    5 * time.Second,
		WriteTimeout:   10 * time.Second,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 8 << 10,
	}
	go func() { log.Fatal(server.Serve(ln)) }()

	// The engine keeps argv for its entire lifetime.
	args := make([]*C.char, len(os.Args)+1)
	for i, arg := range os.Args {
		args[i] = C.CString(arg)
	}
	C.run(C.int(len(os.Args)), &args[0])
}
