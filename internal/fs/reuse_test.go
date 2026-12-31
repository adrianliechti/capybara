package fs

import (
	"bytes"
	"maps"
	"math/rand/v2"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

// Leave only store blocks for the working file and its replacements.
func fillHome(t *testing.T, d block.Device) {
	t.Helper()
	v := new(Volume)
	want(t, v.Mount(d, make([]byte, Memory)), OK)
	want(t, v.Write([]byte("home"), make([]byte, v.FreeBytes()), false), OK)
}

func privateFiles(t *testing.T, d block.Device) *Volume {
	t.Helper()
	v := new(Volume)
	want(t, mount(v, d), OK)
	v.ReuseChunks, v.BatchIO, v.store.BatchIO = true, true, true
	return v
}

func emptyMappings(v *Volume) int {
	n := 0
	for c := range v.handle.chunks {
		if v.mapped(c) && v.emptyChunk(c) {
			n++
		}
	}
	return n
}

func TestReuseChunks(t *testing.T) {
	_, base := large(t, 13)
	d := &measuredDisk{memoryDisk: base}
	disk := &batchDisk{Device: d}
	fillHome(t, disk)
	v := privateFiles(t, disk)
	name := []byte("data")
	body := noise(6*ChunkSize, 33)
	want(t, v.Write(name, body, false), OK)
	e, err := v.Stat(name)
	want(t, err, OK)
	free := v.FreeBytes()
	for i := range 12 {
		at := i * MaxOverwrite % len(body)
		data := noise(MaxOverwrite, uint64(i+3))
		d.read, d.written, d.flushes = 0, 0, 0
		want(t, v.RewriteCached(e.Number, uint64(at), data, e.Size, uint64(i), body[at:at+len(data)]), OK)
		copy(body[at:], data)
		if i > 0 && (d.read != 0 || d.written != len(data)+block.SectorSize || d.flushes != 2) {
			t.Fatal("unexpected reads, writes or flushes", i, d.read, d.written, d.flushes)
		}
		if n := emptyMappings(v); n != MaxOverwrite/ChunkSize || n > len(v.spare) || v.FreeBytes() != free {
			t.Fatal("unavailable space", i, n, v.FreeBytes(), free)
		}
	}
	content(t, v, string(name), body)
	// All space must still be available when the store runs out of
	// unmapped chunks. A new file must see exactly the bytes it wrote.
	other := noise(int(free), 123)
	want(t, v.Write([]byte("other"), other, false), OK)
	if v.FreeBytes() != 0 || emptyMappings(v) != 0 {
		t.Fatal("did not fill the volume")
	}
	content(t, v, "other", other)
	content(t, v, string(name), body)
	want(t, v.Remove([]byte("other")), OK)
	if v.FreeBytes() != free || emptyMappings(v) != 0 {
		t.Fatal("removal kept scratch space")
	}
	data := noise(MaxOverwrite, 92)
	want(t, v.RewriteCached(e.Number, 0, data, e.Size, 25, body[:len(data)]), OK)
	copy(body, data)
	if emptyMappings(v) == 0 {
		t.Fatal("expected a retained mapping")
	}
	want(t, mount(v, disk), OK)
	if v.ReuseChunks || v.Damaged() || v.ReadOnly() || emptyMappings(v) != 0 || v.FreeBytes() != free {
		t.Fatal("remount failed to reclaim empty mappings")
	}
	content(t, v, string(name), body)
}

// Each trial primes the private mount, then cuts power while writing
// into a formerly live chunk. Remount without any of the cached hints.
func TestReusePowerLoss(t *testing.T) {
	mem := newFlaky(8)
	want(t, Format(mem), OK)
	want(t, new(Store).Format(mem), OK)
	disk := &batchDisk{Device: mem}
	fillHome(t, disk)
	v := privateFiles(t, disk)
	name := []byte("record")
	body := noise(3*ChunkSize, 75)
	want(t, v.Write(name, body, false), OK)
	e, why := v.Stat(name)
	want(t, why, OK)
	free := v.FreeBytes()
	before := bytes.Clone(body)
	copy(before, noise(ChunkSize, 9))
	after := bytes.Clone(before)
	copy(after[ChunkSize:], noise(ChunkSize, 68))
	baseline := mem.durable
	rng := rand.New(rand.NewPCG(11, 37))
	for cut := 1; cut <= 128; cut++ {
		mem.durable = maps.Clone(baseline)
		v = privateFiles(t, disk)
		want(t, v.RewriteCached(e.Number, 0, before[:ChunkSize], e.Size, 1, body[:ChunkSize]), OK)
		if emptyMappings(v) != 1 {
			t.Fatal("failed to prime")
		}
		mem.budget = cut
		result := v.RewriteCached(e.Number, ChunkSize, after[ChunkSize:2*ChunkSize], e.Size, 2, before[ChunkSize:2*ChunkSize])
		if result != OK && result != IOError {
			t.Fatal("unexpected result", cut, result)
		}
		mem.powerCycle(rng)
		v = new(Volume)
		want(t, mount(v, disk), OK)
		got, r := read(v, string(name))
		want(t, r, OK)
		want(t, v.Verify(name), OK)
		if v.Damaged() || v.ReadOnly() || emptyMappings(v) != 0 || v.FreeBytes() != free ||
			!bytes.Equal(got, after) && (result == OK || !bytes.Equal(got, before)) {
			t.Fatal("failed recovery", cut, result)
		}
		if result == OK {
			return
		}
	}
	t.Fatal("replacement never finished")
}

// New temporary files can use existing space without a store map
// update. Further appends still favor a contiguous store extent.
func TestPrivateFilePlacement(t *testing.T) {
	for _, private := range []bool{false, true} {
		_, base := large(t, 6)
		disk := &batchDisk{Device: base}
		v := privateFiles(t, disk)
		v.ReuseChunks = private
		free := v.store.Free()
		name := []byte("journal")
		data := noise(ChunkSize+37, 23)
		first := data[:block.MaxBatch+31]
		for range 3 {
			want(t, v.Write(name, nil, false), OK)
			e, r := v.Stat(name)
			want(t, r, OK)
			want(t, v.RewriteCached(e.Number, 0, first, uint64(len(first)), 10, nil), OK)
			content(t, v, string(name), first)
			if (v.store.Free() == free) != private {
				t.Fatal("unexpected first allocation", private, free, v.store.Free())
			}
			want(t, v.Remove(name), OK)
			if v.store.Free() != free {
				t.Fatal("space leaked on unlink")
			}
		}
		want(t, v.Write(name, first, false), OK)
		want(t, v.Write(name, data[len(first):], true), OK)
		if v.store.Free() >= free {
			t.Fatal("stream did not use the store")
		}
		want(t, mount(v, disk), OK)
		content(t, v, string(name), data)
	}
}
