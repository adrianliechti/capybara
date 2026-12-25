//go:build ignore

// Read-only status for update --json. The kernel owns the staged file and both boot slots.
package main

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"unsafe"
)

const (
	controlUpdateRecord = 6
	controlUpdateStep   = 10
)

// versions says what runs, and what else is there.
type versions struct {
	Machine string `json:"machine,omitempty"`
	Version string `json:"version"`
	Slot    string `json:"slot,omitempty"`
	Staged  bool   `json:"staged"`
	Busy    bool   `json:"busy"`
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
	v := versions{Left: number(8), Staged: number(12)&1 != 0, Busy: number(12)&2 != 0, Machine: text(8), Version: text(48), Other: text(48), TakenBack: text(80), Reason: text(80), Problem: text(128)}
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
