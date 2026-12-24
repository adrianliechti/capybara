package terminal

import (
	"strings"
	"testing"
	"unsafe"
)

func feed(t *testing.T, q *Input, s string) string {
	t.Helper()
	var echo []byte
	for i := range len(s) {
		if sig := q.Put(s[i], func(b byte) { echo = append(echo, b) }); sig != 0 {
			t.Fatalf("unexpected signal %d", sig)
		}
	}
	return string(echo)
}

func take(t *testing.T, q *Input, size int, want string, end bool) {
	t.Helper()
	dst := make([]byte, size)
	n, done := q.Read(dst)
	if string(dst[:n]) != want || done != end {
		t.Fatalf("read %q end=%t, want %q end=%t", dst[:n], done, want, end)
	}
}

func TestCanonicalInput(t *testing.T) {
	var q Input
	q.Init(true)
	if unsafe.Sizeof(q.mode) != 36 {
		t.Fatal("TCGETS changes 36 bytes")
	}
	if got := feed(t, &q, "aé\x7fb"); got != "aé\b \bb" {
		t.Fatal(got)
	}
	if q.Pending() != 0 || q.Readable() || q.Available() != 0 {
		t.Fatal("read exposed an unfinished line")
	}
	feed(t, &q, "\rcdef\x04\x04gh\n")
	if !q.Readable() || q.Available() != 10 {
		t.Fatal(q.Available())
	}
	take(t, &q, 64, "ab\n", true)
	take(t, &q, 2, "cd", false)
	take(t, &q, 2, "ef", true) // EOF exactly at the read boundary
	take(t, &q, 64, "", true)
	take(t, &q, 64, "gh\n", true)
	feed(t, &q, "\x04")
	if !q.Readable() || q.Available() != 0 {
		t.Fatal("empty EOF must wake poll")
	}
	take(t, &q, 1, "", true)
	if q.Readable() {
		t.Fatal("EOF stuck")
	}
}

func TestLineEditing(t *testing.T) {
	var q Input
	q.Init(true)
	feed(t, &q, "one\n\x7fabc\x15part two \x17three\x16\x03\n")
	take(t, &q, 64, "one\n", true)
	take(t, &q, 64, "part three\x03\n", true)
	feed(t, &q, "unfinished")
	m := q.Mode()
	m.Local &^= canon | echo
	q.Set(m)
	take(t, &q, 10, "unfinished", true)
	if got := feed(t, &q, "raw"); got != "" {
		t.Fatal("unexpected echo", got)
	}
	m.Local |= canon
	q.Set(m)
	feed(t, &q, "x\x04\x04y")
	take(t, &q, 5, "raw", true)
	m.Local &^= canon
	q.Set(m)
	take(t, &q, 5, "xy", true)
}

func TestInputSignals(t *testing.T) {
	var q Input
	q.Init(true)
	for _, pair := range [][2]byte{{3, 2}, {28, 3}, {26, 20}} {
		feed(t, &q, "queued\npending")
		if got := q.Put(pair[0], func(byte) {}); got != pair[1] || q.Space() != 4096 {
			t.Fatal(got, q.Space())
		}
	}
	m := q.Mode()
	m.Local |= noFlush
	m.Chars[intr] = 5
	q.Set(m)
	feed(t, &q, "queued\n\x03")
	if sig := q.Put(5, func(byte) {}); sig != 2 {
		t.Fatal(sig)
	}
	take(t, &q, 20, "queued\n", true)
	feed(t, &q, "\n")
	take(t, &q, 20, "\x03\n", true)
	q.Init(false)
	if got := feed(t, &q, "\x00\x03\r\n"); got != "" {
		t.Fatal(got)
	}
	take(t, &q, 20, "\x00\x03\r\n", true)
}

func TestInputWrap(t *testing.T) {
	var q Input
	q.Init(true)
	for range 7 {
		feed(t, &q, "abc\n"+strings.Repeat("x", 4500)+"\n")
		if q.Space() != 0 {
			t.Fatal("delimiter did not fit")
		}
		take(t, &q, 8, "abc\n", true)
		take(t, &q, 4096, strings.Repeat("x", 4091)+"\n", true)
		feed(t, &q, "abc\n")
		take(t, &q, 8, "abc\n", true)
	}
}

func TestInputThresholds(t *testing.T) {
	var q Input
	q.Init(false)
	check := func(size uint64, wait bool, delay uint64) {
		t.Helper()
		if w, d := q.Wait(size); w != wait || d != delay {
			t.Fatalf("Wait(%d) = %t %d, want %t %d", size, w, d, wait, delay)
		}
	}
	m := q.Mode()
	m.Chars[vmin] = 3
	q.Set(m)
	check(8, true, 0)
	feed(t, &q, "ab")
	check(8, true, 0)
	check(2, false, 0)
	if q.Readable() {
		t.Fatal("poll ignored VMIN")
	}
	m.Chars[vtime] = 7
	q.Set(m)
	if !q.Readable() {
		t.Fatal("inter-byte timeout did not wake poll")
	}
	check(8, true, 7)
	q.Flush()
	check(8, true, 0)
	m.Chars[vmin] = 0
	q.Set(m)
	check(8, true, 7)
	feed(t, &q, "x")
	check(8, false, 7)
	q.Flush()
	m.Chars[vtime] = 0
	q.Set(m)
	check(8, false, 0)
}
