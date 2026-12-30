package fs

import (
	"bytes"
	"testing"
)

func TestHostClock(t *testing.T) {
	v, disk := large(t, 8)
	// A legacy file has no timestamp field. An explicit epoch does.
	want(t, v.Write([]byte("old"), []byte("untouched"), false), OK)
	want(t, v.CreateFile([]byte("epoch"), 0600, 0, true), OK)
	want(t, v.Commit(), OK)
	now := uint64(1800000000) * 1e9
	v.SetClock(func() uint64 { return now })
	check := func(name string, mode, modified uint64) {
		t.Helper()
		item, err := v.Stat([]byte(name))
		want(t, err, OK)
		if m, ts := v.Attributes(item.Number); m != mode || ts != modified {
			t.Fatalf("%s: got %o %d, want %o %d", name, m, ts, mode, modified)
		}
	}
	check("old", 0644, now)
	check("epoch", 0600, 0)
	now++
	created := now
	want(t, v.MakeDirectory([]byte("local")), OK)
	want(t, v.CreateDirectory([]byte("private"), 0700, now), OK)
	_, err := v.HostIO(HostMkdir, []byte("remote"), 0, nil, now)
	want(t, err, OK)
	want(t, v.Write([]byte("local/file"), []byte("hello"), false), OK)
	check("local/file", 0644, created)
	now++
	updated := now
	want(t, v.Write([]byte("local/file"), []byte(" world"), true), OK)
	v.Unmount()
	want(t, mount(v, disk), OK)
	now++
	v.SetClock(func() uint64 { return now })
	check("old", 0644, now)
	check("epoch", 0600, 0)
	check("local", 0755, created)
	check("private", 0700, created)
	check("remote", 0755, created)
	check("local/file", 0644, updated)
	content(t, v, "local/file", []byte("hello world"))
}

func TestHostDirectoryEntry(t *testing.T) {
	const id = "842422f2-6813-4f41-9ffb-d0297db0a305"
	var entry HostEntry
	for path, want := range map[string]string{
		"/": "/", "/mnt": "mnt", "/mnt/by-uuid": "by-uuid",
		"/mnt/by-uuid/" + id: id, "/mnt/archive": "archive", "archive": "archive",
	} {
		entry.Directory([]byte(path))
		if got := string(bytes.TrimRight(entry.Name[:], "\x00")); got != want {
			t.Errorf("directory %q returned %q, want %q", path, got, want)
		}
	}
}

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

func TestHostVolumeDirectory(t *testing.T) {
	v, _ := large(t, 8)
	dir := []byte(VolumeDir)
	want(t, v.MakeDirectory(dir), BadName)
	want(t, v.Write(dir, []byte("other"), false), BadName)
	want(t, v.Write([]byte("note"), nil, false), OK)
	want(t, v.Rename([]byte("note"), dir), BadName)
	want(t, v.MakeDirectory([]byte("app")), OK)
	want(t, v.MakeDirectory([]byte("app/.volumes")), OK)
	want(t, v.MakeDirectory([]byte(".volumes2")), OK)
	for _, path := range []string{"app/.volumes", ".volumes2", ".files", "app/data"} {
		if _, ok := v.BlockPath([]byte(path)); ok {
			t.Fatal("mistook a file for a block volume", path)
		}
	}
	want(t, v.store.Create([]byte("db"), DiskVolume, 1<<30), OK)
	want(t, v.store.Create([]byte("launcher"), ImageVolume, 1000), OK)
	var e HostEntry
	at, n := v.NextBlock(0, nil, &e)
	if string(e.Name[:n]) != "db" || e.Mode != HostBlock || e.Size != 1<<30 {
		t.Fatal(e)
	}
	at, n = v.NextBlock(at, nil, &e)
	if string(e.Name[:n]) != "launcher" || e.Mode != HostBlock|HostImage || e.Size != 1000 {
		t.Fatal(e)
	}
	if _, n := v.NextBlock(at, nil, &e); n != 0 {
		t.Fatal("exposed the file area")
	}
	for _, name := range []string{"db", "launcher", ".files", "missing", "other/db"} {
		child, ok := v.BlockPath([]byte(".volumes/" + name))
		if !ok || string(child) != name {
			t.Fatal(name)
		}
		if _, n := v.NextBlock(0, child, &e); (n != 0) != (name == "db" || name == "launcher") {
			t.Fatal(name, e)
		}
	}

	// Private application filesystems retain Unix names. Simulate a
	// pre-existing .volumes folder on a host disk and move it aside.
	v.UnixNames = true
	want(t, v.MakeDirectory(dir), OK)
	want(t, v.Write([]byte(".volumes/db"), []byte("saved"), false), OK)
	v.UnixNames = false
	if _, ok := v.BlockPath(dir); ok {
		t.Fatal("hid an existing folder")
	}
	want(t, v.Rename(dir, []byte("older")), OK)
	content(t, v, "older/db", []byte("saved"))
	if _, ok := v.BlockPath(dir); !ok {
		t.Fatal("no block directory after rename")
	}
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

func TestHostReplace(t *testing.T) {
	v, d := large(t, 12)
	from, to := []byte("tmp"), []byte("site/config")
	data := noise(2*MaxSize+27, 134)
	want(t, v.MakeDirectory([]byte("site")), OK)
	want(t, v.CreateFile(from, 0600, 1234, true), OK)
	want(t, v.Append(data), OK)
	want(t, v.Commit(), OK)
	want(t, v.Write(to, []byte("old"), false), OK)
	want(t, v.ReplaceFile(from, from), OK)
	want(t, v.ReplaceFile(from, []byte("site")), IsDirectory)
	want(t, v.ReplaceFile([]byte("site"), from), NotDirectory)
	want(t, v.Rename(from, to), Exists)
	want(t, v.ReplaceFile(from, to), OK)
	v = new(Volume)
	want(t, mount(v, d), OK)
	content(t, v, string(to), data)
	_, err := v.Stat(from)
	want(t, err, NotFound)
	f, err := v.Stat(to)
	want(t, err, OK)
	if mode, modified := v.Attributes(f.Number); mode != 0600 || modified != 1234 {
		t.Fatalf("after replacement: %o at %d", mode, modified)
	}
	want(t, v.ReplaceFile(to, from), OK)
	content(t, v, string(from), data)
	want(t, v.Write(to, nil, false), OK)
	want(t, v.ReplaceFile(to, from), OK)
	content(t, v, string(from), nil)
}

func TestHostReplaceFull(t *testing.T) {
	v, _ := small(t)
	from, to := []byte("tmp"), []byte("config")
	want(t, v.Write(to, []byte("old"), false), OK)
	data := noise(int(v.FreeBytes()), 19)
	want(t, v.Write(from, data, false), OK)
	want(t, v.ReplaceFile(from, to), NoSpace)
	content(t, v, string(to), []byte("old"))
	content(t, v, string(from), data)
	want(t, v.Remove(from), OK)
}

// Interrupt every transfer in order, including the flush after publishing
// the new destination and the removal of the temporary file.
func TestInterruptedHostReplace(t *testing.T) {
	from, to := []byte("tmp"), []byte("config")
	data := noise(MaxSize+1, 57)
	for step := 1; ; step++ {
		v, d := small(t)
		want(t, v.Write(to, []byte("old"), false), OK)
		want(t, v.Write(from, data, false), OK)
		d.failAt = d.steps + step
		result := v.ReplaceFile(from, to)
		complete := d.steps < d.failAt
		d.failAt = 0
		v = new(Volume)
		want(t, mount(v, d), OK)
		got, err := read(v, string(to))
		want(t, err, OK)
		want(t, v.Verify(to), OK)
		if string(got) != "old" && !bytes.Equal(got, data) || v.Damaged() {
			t.Fatalf("torn destination at step %d", step)
		}
		if _, err = v.Stat(from); err == OK {
			content(t, v, string(from), data)
			if result == OK {
				t.Fatalf("temporary survived a successful rename at %d", step)
			}
		} else if err != NotFound || !bytes.Equal(got, data) {
			t.Fatalf("lost data at step %d: %s", step, err)
		}
		if complete {
			want(t, result, OK)
			break
		}
	}
}

func TestOpenHostIdentity(t *testing.T) {
	v, d := large(t, 8)
	ids := new(NodeIDs)
	v.TrackNodes(ids, 9)
	a, b := []byte("item"), []byte("moved")
	want(t, v.Write(a, []byte("initial"), false), OK)
	item, err := v.Stat(a)
	want(t, err, OK)
	id, g := v.Identity(item.Number)
	if id != 9 {
		t.Fatal("missing mount identity")
	}
	want(t, v.Rename(a, b), OK)
	_, err = v.HostIO(HostAppend, b, 0, []byte("second"), 1)
	want(t, err, OK)
	if m, n := v.Identity(item.Number); m != id || n != g {
		t.Fatal("rename or write lost identity")
	}
	want(t, v.Write(a, []byte("replacement"), false), OK)
	want(t, v.ReplaceFile(a, b), OK)
	if _, n := v.Identity(item.Number); n == g {
		t.Fatal("replacement retained old descriptor")
	}
	_, g = v.Identity(item.Number)
	want(t, v.Remove(b), OK)
	if _, n := v.Identity(item.Number); n == g {
		t.Fatal("removal retained old descriptor")
	}
	v.Unmount()
	if m, _ := v.Identity(0); m != 0 {
		t.Fatal("unmounted volume has an identity")
	}
	want(t, mount(v, d), OK)
	v.TrackNodes(ids, 10)
	if m, _ := v.Identity(item.Number); m == id || m == 0 {
		t.Fatal("reused mount identity")
	}
}

func TestShareHandleReuse(t *testing.T) {
	v, _ := large(t, 8)
	ids := new(NodeIDs)
	v.TrackNodes(ids, 9)
	h := v.ShareHandles()
	initial, unchanged := h.Handle(v, 1), h.Handle(v, MaxFiles)
	last := initial
	for range 20000 {
		v.invalidateNode(1)
		issued := h.Handle(v, 1)
		if issued <= last || h.Number(v, issued) != 1 || h.Number(v, last) != 0 || h.Number(v, initial) != 0 {
			t.Fatalf("old handle %d, new %d", last, issued)
		}
		last = issued
	}
	if h.Number(v, unchanged) != MaxFiles || h.Number(v, ShareRoot) != 0 || h.Number(v, ShareMask+1) != 0 {
		t.Fatal("unrelated or reserved handle")
	}
	ids.serial = ShareMask
	v.invalidateNode(1)
	if h.Handle(v, 1) != 0 {
		t.Fatal("wrapped a handle")
	}
	fresh := v.ShareHandles()
	if fresh.Number(v, fresh.Handle(v, 1)) != 1 {
		t.Fatal("old churn carried over to a new grant")
	}
	v.TrackNodes(ids, 10)
	if h.Number(v, unchanged) != 0 || fresh.Handle(v, 1) != 0 {
		t.Fatal("reused a handle on another mount")
	}
}
