//go:build ignore

// Updates of Capybara itself. The kernel checks and stores them, and this only
// carries them there.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	controlUpdate       = 5
	controlUpdateRecord = 6
)

// versions says what runs, and what else is there.
type versions struct {
	Machine string `json:"machine,omitempty"`
	Version string `json:"version"`
	Slot    string `json:"slot,omitempty"`
	// State is kept, trial, or restarting before the other version starts.
	State string `json:"state,omitempty"`
	Left  int    `json:"seconds_left,omitempty"`
	Other string `json:"other,omitempty"`
	// TakenBack is the version that did not work last, and Reason why.
	TakenBack string `json:"taken_back,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Problem is why there are no updates, or what does not work yet.
	Problem string `json:"problem,omitempty"`
}

// readVersions reads the kernel's updateRecord.
func readVersions() (versions, error) {
	b := make([]byte, 16+8+2*48+2*80+128)
	if _, _, errno := syscall.RawSyscall6(sysControl, controlUpdateRecord, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, 0, 0); errno != 0 {
		return versions{}, errno
	}
	number := func(at int) int { return int(binary.LittleEndian.Uint32(b[at:])) }
	at := 16
	text := func(size int) string {
		s, _, _ := bytes.Cut(b[at:at+size], []byte{0})
		at += size
		return string(s)
	}
	slot, trial := number(0), number(4)
	v := versions{Left: number(8), Machine: text(8), Version: text(48), Other: text(48), TakenBack: text(80), Reason: text(80), Problem: text(128)}
	if v.Machine == "" {
		return v, nil
	}
	v.Slot = string(rune('A' + slot - 1))
	switch trial {
	case 0:
		v.State = "kept"
	case slot:
		v.State = "trial"
	default:
		v.State = "restarting"
	}
	return v, nil
}

func getVersions(w http.ResponseWriter, r *http.Request) {
	v, err := readVersions()
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

var updating sync.Mutex

func putUpdate(w http.ResponseWriter, r *http.Request) {
	if !updating.TryLock() {
		fail(w, http.StatusConflict, errors.New("another update is on its way"))
		return
	}
	defer updating.Unlock()
	if r.ContentLength <= 0 || r.ContentLength%512 != 0 {
		fail(w, http.StatusBadRequest, errors.New("this is no update, or it is incomplete"))
		return
	}
	b, message := make([]byte, 64<<10), make([]byte, 256)
	for at := int64(0); ; {
		part := b[:min(r.ContentLength-at, int64(len(b)))]
		if _, err := io.ReadFull(r.Body, part); err != nil {
			fail(w, http.StatusBadRequest, fmt.Errorf("the update is incomplete: %v", err))
			return
		}
		// Without a part, the kernel checks all of it.
		n, _, errno := syscall.RawSyscall6(sysControl, controlUpdate, uintptr(at), uintptr(unsafe.Pointer(&b[0])), uintptr(len(part)),
			uintptr(unsafe.Pointer(&message[0])), uintptr(len(message)))
		if errno != 0 {
			fail(w, http.StatusInternalServerError, errno)
			return
		}
		if n != 0 {
			fail(w, http.StatusConflict, errors.New(string(message[:n])))
			return
		}
		if len(part) == 0 {
			break
		}
		at += int64(len(part))
	}
	w.WriteHeader(http.StatusAccepted)
}

func switchVersion(w http.ResponseWriter, r *http.Request) {
	out, err := shell("update switch")
	if problem, ok := strings.CutPrefix(out, "error: "); ok && err == nil {
		err = errors.New(strings.TrimSpace(problem))
	}
	if err != nil {
		fail(w, http.StatusConflict, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func handleUpdates(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/update", getVersions)
	mux.HandleFunc("PUT /v1/update", putUpdate)
	mux.HandleFunc("POST /v1/update/switch", switchVersion)
}
