package fs

import "testing"

func TestIdentity(t *testing.T) {
	id := NewUUID([16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9})
	if string(id[:]) != "01020304-0506-4708-8900-000000000000" || !id.Valid() {
		t.Fatal(string(id[:]))
	}
	v, d := small(t)
	for _, name := range []string{"main", "by-uuid", ".", "..", "usb:disk", "two disks", "a/b"} {
		want(t, v.Identify(id, []byte(name)), BadName)
	}
	want(t, v.Identify(id, []byte("archive")), OK)
	id = NewUUID([16]byte{42})
	want(t, v.Identify(id, v.Label()), OK)
	for i := range 2 {
		d.b[BlockSize*i] ^= 1
		want(t, mount(v, d), OK)
		if v.UUID != id || string(v.Label()) != "archive" {
			t.Fatal("lost disk identity")
		}
	}
	d.ro = true
	want(t, mount(v, d), OK)
	want(t, v.Identify(id, []byte("other")), ReadOnly)
}

func TestRelabelInterrupted(t *testing.T) {
	for at := 1; at <= 4; at++ {
		v, d := small(t)
		id := NewUUID([16]byte{1})
		want(t, v.Identify(id, []byte("before")), OK)
		d.steps, d.failAt = 0, at
		want(t, v.Identify(id, []byte("after")), IOError)
		want(t, mount(v, d), OK)
		label := string(v.Label())
		if v.UUID != id || (label != "before" && label != "after") {
			t.Fatalf("interruption %d: %s", at, label)
		}
		d.b[0] ^= 1
		want(t, mount(v, d), OK)
		if v.UUID != id || string(v.Label()) != label {
			t.Fatalf("interruption %d left disagreeing superblocks", at)
		}
	}
}
