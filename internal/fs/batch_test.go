package fs

import (
	"bytes"
	"slices"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

// Record the transfers passed down to the device. Preserve the test
// disk's normal fault injection and sector checks underneath.
type batchDisk struct {
	block.Device
	requests []int
}

func (d *batchDisk) Write(sector uint64, b []byte) bool {
	if len(b) <= block.MaxTransfer {
		return d.Device.Write(sector, b)
	}
	if !block.ValidBatch(d.Sectors(), sector, len(b)) {
		return false
	}
	d.requests = append(d.requests, len(b))
	for len(b) > 0 {
		n := min(len(b), block.MaxTransfer)
		if !d.Device.Write(sector, b[:n]) {
			return false
		}
		b = b[n:]
		sector += uint64(n / block.SectorSize)
	}
	return true
}

func TestRewriteBatch(t *testing.T) {
	for _, hit := range []bool{false, true} {
		source := "miss/"
		if hit {
			source = "hit/"
		}
		t.Run(source+"one", func(t *testing.T) { rewriteBatch(t, hit, block.MaxBatch, []int{block.MaxBatch}) })
		t.Run(source+"two", func(t *testing.T) { rewriteBatch(t, hit, MaxOverwrite, []int{block.MaxBatch, block.MaxBatch}) })
		t.Run(source+"tail", func(t *testing.T) { rewriteBatch(t, hit, block.MaxBatch+BlockSize, []int{block.MaxBatch}) })
	}
}

func rewriteBatch(t *testing.T, hit bool, n int, batches []int) {
	v, base := small(t)
	v.UnixNames = true
	d := &measuredDisk{memoryDisk: base}
	batch := &batchDisk{Device: d}
	want(t, mount(v, batch), OK)
	v.BatchWrites = true
	data := noise(1<<20, 13)
	patch := noise(n, 22)
	name := []byte("aligned")
	want(t, v.Write(name, data, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	old := data[MaxSize : MaxSize+len(patch)]
	free := v.FreeBytes()
	d.read, d.written, d.flushes = 0, 0, 0
	var previous []byte
	reads := len(patch)
	if hit {
		previous, reads = old, 0
	}
	want(t, v.RewriteCached(e.Number, MaxSize, patch, e.Size, 2, previous), OK)
	if !slices.Equal(batch.requests, batches) || d.read != reads ||
		d.written != len(patch)+block.SectorSize || d.flushes != 2 {
		t.Fatal("unexpected I/O or flush count", batch.requests, d.read, d.written, d.flushes)
	}
	copy(old, patch)
	want(t, mount(v, d), OK)
	if v.BatchWrites || v.Damaged() || v.FreeBytes() != free {
		t.Fatal("bad remount or retained writer")
	}
	want(t, v.Verify(name), OK)
	content(t, v, string(name), data)
}

// The single logical range straddles two shared chunks. A clone must
// keep the original data on both sides of the boundary.
func TestStoreBatchClone(t *testing.T) {
	d := newFlaky(12)
	want(t, new(Store).Format(d), OK)
	batch := &batchDisk{Device: d}
	s := mountStore(t, batch)
	want(t, s.Create([]byte("a"), DiskVolume, 2*ChunkSize), OK)
	a := openStore(t, s, "a")
	before := noise(2*ChunkSize, 111)
	want(t, s.Write(a, 0, before), OK)
	want(t, s.Flush(), OK)
	want(t, s.Clone([]byte("a"), []byte("b")), OK)
	s.BatchWrites = true
	const lead = 96 << 10
	const at = ChunkSize - lead
	patch := noise(block.MaxBatch, 13)
	want(t, s.Write(a, at, patch), OK)
	want(t, s.Flush(), OK)
	if !slices.Equal(batch.requests, []int{lead, len(patch) - lead}) {
		t.Fatal("wrong chunk boundary", batch.requests)
	}
	want(t, s.Mount(d, make([]byte, StoreMemory(StoreChunks(d.Sectors())))), OK)
	if s.BatchWrites {
		t.Fatal("large writes stayed enabled across mounts")
	}
	audit(t, s)
	after := bytes.Clone(before)
	copy(after[at:], patch)
	got := make([]byte, len(before))
	for name, data := range map[string][]byte{"a": after, "b": before} {
		want(t, s.Read(openStore(t, s, name), 0, got), OK)
		if !bytes.Equal(got, data) {
			t.Fatal("damaged clone or original", name)
		}
	}
}

// Even if the home supports a large write, a secondary store may
// need four ordinary transfers. Force allocation outside the home.
func TestBatchOnSeparateStore(t *testing.T) {
	// The volume validates outside extents against the size of the
	// home device at mount time. Give both views the same capacity.
	v, home := large(t, 6)
	d := &batchDisk{Device: home}
	want(t, v.Mount(d, make([]byte, Memory)), OK)
	v.BatchWrites = true
	body := noise(int(v.FreeBytes()), 43)
	name := []byte("file")
	want(t, v.Write(name, body, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	_, extra := large(t, 6)
	s := mountStore(t, extra)
	n := StoreChunks(extra.Sectors())
	extend := func() { want(t, v.Extend(s, make([]uint64, n*ExtendWords), make([]uint32, n)), OK) }
	extend()
	patch := noise(block.MaxBatch, 61)
	want(t, v.RewriteCached(e.Number, MaxSize, patch, e.Size, 20, nil), OK)
	if len(d.requests) != 0 {
		t.Fatal("sent a store write to the home")
	}
	copy(body[MaxSize:], patch)
	want(t, v.Mount(home, make([]byte, Memory)), OK)
	s = mountStore(t, extra)
	extend()
	if v.Damaged() || v.ReadOnly() {
		t.Fatal("damaged after independent remounts")
	}
	want(t, v.Verify(name), OK)
	content(t, v, string(name), body)
}
