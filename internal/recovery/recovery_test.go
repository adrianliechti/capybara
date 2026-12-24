package recovery

import (
	"strings"
	"testing"
)

func TestRecord(t *testing.T) {
	var r Record
	if r.Valid() {
		t.Fatal("empty memory is a record")
	}
	var tail Tail
	for _, ch := range []byte("first\r\nsec\x1bond\npanic: here\n") {
		tail.Put(ch)
	}
	r.State, r.Ran = Crashed, 20
	r.Take(&tail, uint64(strings.Index("first\nsec.ond\npanic: here\n", "panic")))
	r.Seal()
	if text := string(r.Text[:r.Size]); !r.Valid() || text != "first\nsec.ond\npanic: here\n" || text[r.Message:] != "panic: here\n" {
		t.Fatalf("%q, message at %d", text, r.Message)
	}
	for _, change := range []func(*Record){
		func(r *Record) { r.Text[3] ^= 1 },
		func(r *Record) { r.Text[MaxText-1] = 1 },
		func(r *Record) { r.Size = MaxText + 1 },
		func(r *Record) { r.Row++ },
		func(r *Record) { r.State = Running },
		func(r *Record) { r.magic++ },
	} {
		bad := r
		change(&bad)
		if bad.Valid() {
			t.Fatal("accepted a damaged record")
		}
	}
}

func TestTail(t *testing.T) {
	var tail Tail
	line := strings.Repeat("x", 99) + "\n"
	for range 100 {
		for _, ch := range []byte(line) {
			tail.Put(ch)
		}
	}
	var r Record
	message := tail.Count
	for _, ch := range []byte("Kernel panic\n") {
		tail.Put(ch)
	}
	r.Take(&tail, message)
	text := string(r.Text[:r.Size])
	if !strings.HasPrefix(text, line) || text[r.Message:] != "Kernel panic\n" || len(text) < MaxText-len(line) {
		t.Fatalf("%d, message at %d, %.200q", r.Size, r.Message, text)
	}
	// A message that is longer than the record, and none at all.
	r.Take(&tail, 0)
	if r.Message != 0 || r.Size != MaxText-1 {
		t.Fatal(r.Message, r.Size)
	}
	r.Take(&tail, tail.Count+5)
	if r.Message != r.Size {
		t.Fatal(r.Message, r.Size)
	}
}

// What is secret does not get into the log.
func TestTailHides(t *testing.T) {
	var tail Tail
	var r Record
	for _, part := range []string{"token ", "\x00secret\n", " end\n"} {
		tail.Hide = part[0] == 0
		for i := range len(part) {
			if part[i] != 0 {
				tail.Put(part[i])
			}
		}
	}
	r.Take(&tail, tail.Count)
	if got := string(r.Text[:r.Size]); got != "token ******* end\n" {
		t.Errorf("%q", got)
	}
}

func TestRow(t *testing.T) {
	r := Record{State: Running, Ran: 20}
	for want := uint32(1); want < 6; want++ {
		if r.Row = r.Next(); r.Row != want {
			t.Fatal(r.Row, want)
		}
		r.State = Crashed
	}
	if r.Ran = stable; r.Next() != 1 {
		t.Fatal("a late crash counts with those before it")
	}
	if r.State, r.Ran = Ended, 1; r.Next() != 0 {
		t.Fatal("a reboot is no crash")
	}
}

func TestLog(t *testing.T) {
	var log []byte
	buffer := make([]byte, 2*MaxLog)
	for i := range 40 {
		entry := Mark + strings.Repeat(string(rune('A'+i)), 2000) + "\n"
		n := Log(buffer, []byte(entry), log)
		log = append([]byte{}, buffer[:n]...)
		if n > MaxLog || !strings.HasPrefix(string(log), entry) {
			t.Fatal(i, n)
		}
	}
	entries := strings.Split(strings.TrimPrefix(string(log), Mark), "\n"+Mark)
	if len(entries) != MaxLog/2005 {
		t.Fatal(len(entries))
	}
	for i, e := range entries {
		if len(strings.TrimSuffix(e, "\n")) != 2000 || e[0] != byte('A'+39-i) {
			t.Fatalf("entry %d: %.10q, %d", i, e, len(e))
		}
	}
	// A file that somebody else wrote.
	if n := Log(buffer, []byte("=== new\n"), []byte(strings.Repeat("y", MaxLog))); n != 8 {
		t.Fatal(n)
	}
}

func TestRetry(t *testing.T) {
	var r Retry
	for i, want := range []uint64{1, 2, 4, 8, 16, 32, 60, 60, 60} {
		if got := r.Next(5); got != want {
			t.Fatal(i, got, want)
		}
	}
	if got := r.Next(healthy); got != 1 || r.Next(0) != 2 {
		t.Fatal(got)
	}
}
