package fs

import (
	"bytes"
	"testing"
)

func TestHostFiles(t *testing.T) {
	v, _ := large(t, 8)
	name := []byte("dir/data")
	op := func(h uint64, off uint64, b []byte, expected Result) {
		t.Helper()
		n, err := v.HostIO(h, name, off, b, 100)
		if err != expected || err == OK && h != HostRead && n != len(b) {
			t.Fatalf("%d: %d bytes, %s", h, n, err)
		}
	}
	if _, err := v.HostIO(HostMkdir, []byte("dir"), 0, nil, 100); err != OK {
		t.Fatal(err)
	}
	op(HostCreate, 0, []byte("old"), OK)
	op(HostCreate, 0, nil, Exists)
	wantData := bytes.Repeat([]byte("large\n\x00"), 50001)
	op(HostPut, 0, wantData, OK)
	op(HostWrite, 51, []byte("new"), OK)
	copy(wantData[51:], "new")
	data := make([]byte, len(wantData))
	op(HostRead, 0, data, OK)
	if !bytes.Equal(data, wantData) {
		t.Fatal("positioned write")
	}
	op(HostResize, 55, nil, OK)
	if got, err := v.Read(name); err != OK || !bytes.Equal(got, wantData[:55]) {
		t.Fatal("truncate", err)
	}
	op(HostAppend, 0, []byte("end"), OK)
	if got, err := v.Read(name); err != OK || len(got) != 58 || string(got[55:]) != "end" {
		t.Fatal("append", err)
	}
	space := make([]byte, 32)
	op(HostSpace, 0, space, OK)
	if u64(space[8:])*BlockSize != v.FreeBytes() || u64(space) != u64(space[8:])+1 || u64(space[16:]) != u64(space[24:])+2 {
		t.Fatal("space", space)
	}
	op(HostRmdir, 0, nil, NotDirectory)
	op(HostUnlink, 0, nil, OK)
	op(HostRead, 0, data, NotFound)
}

func TestInterruptedHostUpload(t *testing.T) {
	for i := 1; i <= 10; i++ {
		v, d := small(t)
		name := []byte("compose.yaml")
		want(t, v.Write(name, []byte("old"), false), OK)
		d.failAt = d.steps + i
		data := bytes.Repeat([]byte("new"), 913)
		_, err := v.HostIO(HostPut, name, 0, data, 100)
		d.failAt = 0
		v = &Volume{}
		want(t, mount(v, d), OK)
		got, read := v.Read(name)
		if read != OK || !bytes.Equal(got, data) && string(got) != "old" || err == OK && !bytes.Equal(got, data) {
			t.Fatalf("failure at step %d: write %s, read %s, %d bytes", i, err, read, len(got))
		}
	}
}
