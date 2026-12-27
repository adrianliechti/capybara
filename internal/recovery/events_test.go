package recovery

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestEvents(t *testing.T) {
	var log Events
	read := func(n uint64) string {
		a, b := log.Last(n)
		return string(a) + string(b)
	}
	const all = ^uint64(0)
	if got := read(all); got != "" {
		t.Fatal(got)
	}
	log.Add([]byte("[0s] "), []byte("boot"))
	log.Add([]byte("[1s] "), []byte("disk\r\n\x1b[2J\x7f"))
	if got := read(all); got != "[0s] boot\n[1s] disk???[2J?\n" {
		t.Fatalf("unsafe event %q", got)
	}
	if read(0) != "" || read(1) != "[1s] disk???[2J?\n" || read(2) != read(all) {
		t.Fatal("incorrect line limit")
	}

	// Fill to precisely one ring, then wrap in the middle of a line.
	log.Add(nil, bytes.Repeat([]byte{'a'}, EventBytes-1))
	if got := read(all); len(got) != EventBytes || strings.Count(got, "\n") != 1 || got[0] != 'a' {
		t.Fatal("failed to retain one exact-size entry")
	}
	log.Add(nil, []byte("after"))
	log.Add(nil, bytes.Repeat([]byte{'b'}, EventBytes))
	if got := read(all); got != "after\n" {
		t.Fatalf("failed to drop whole entries: %d bytes", len(got))
	}
}

func TestEventsWrap(t *testing.T) {
	var log Events
	var want []string
	size := 0
	for i := range 30000 {
		line := fmt.Sprintf("[%ds] %s\n", i, strings.Repeat("x", 42+i%173))
		log.Add(nil, []byte(line[:len(line)-1]))
		want = append(want, line)
		size += len(line)
		for size > EventBytes {
			size -= len(want[0])
			want = want[1:]
		}
		if i%1021 != 0 && i != 29999 {
			continue
		}
		for _, n := range []int{0, 1, 50, 1024, len(want), len(want) + 1, EventBytes} {
			a, b := log.Last(uint64(n))
			if string(a)+string(b) != strings.Join(want[max(0, len(want)-n):], "") {
				t.Fatalf("at event %d last %d entries were incomplete or out of order", i, n)
			}
		}
	}
}
