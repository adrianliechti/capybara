package fs

import (
	"bytes"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

// Record the transfers passed down to the device. Preserve the test
// disk's normal fault injection and sector checks underneath.
type batchDisk struct {
	block.Device
	requests, reads []int
}

func (d *batchDisk) Read(sector uint64, b []byte) bool {
	return d.transfer(sector, b, d.Device.Read, &d.reads)
}

func (d *batchDisk) Write(sector uint64, b []byte) bool {
	return d.transfer(sector, b, d.Device.Write, &d.requests)
}

func (d *batchDisk) transfer(sector uint64, b []byte, move func(uint64, []byte) bool, record *[]int) bool {
	if len(b) <= block.MaxTransfer {
		return move(sector, b)
	}
	if !block.ValidBatch(d.Sectors(), sector, len(b)) {
		return false
	}
	*record = append(*record, len(b))
	for len(b) > 0 {
		n := min(len(b), block.MaxTransfer)
		if !move(sector, b[:n]) {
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
		t.Run(source+"two", func(t *testing.T) { rewriteBatch(t, hit, 2*block.MaxBatch, []int{block.MaxBatch, block.MaxBatch}) })
		t.Run(source+"window", func(t *testing.T) {
			var parts []int
			for range MaxOverwrite / block.MaxBatch {
				parts = append(parts, block.MaxBatch)
			}
			rewriteBatch(t, hit, MaxOverwrite, parts)
		})
		t.Run(source+"tail", func(t *testing.T) { rewriteBatch(t, hit, block.MaxBatch+BlockSize, []int{block.MaxBatch}) })
	}
}

func rewriteBatch(t *testing.T, hit bool, n int, batches []int) {
	v, base := small(t)
	v.UnixNames = true
	d := &measuredDisk{memoryDisk: base}
	batch := &batchDisk{Device: d}
	want(t, mount(v, batch), OK)
	v.BatchIO = true
	data := noise(max(1<<20, n+2*MaxSize), 13)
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
	if v.BatchIO || v.Damaged() || v.FreeBytes() != free {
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
	s.BatchIO = true
	const lead = 96 << 10
	const at = ChunkSize - lead
	patch := noise(block.MaxBatch, 13)
	want(t, s.Write(a, at, patch), OK)
	want(t, s.Flush(), OK)
	if !slices.Equal(batch.requests, []int{lead, len(patch) - lead}) {
		t.Fatal("wrong chunk boundary", batch.requests)
	}
	batch.reads = nil
	check := make([]byte, len(patch))
	want(t, s.Read(a, at, check), OK)
	if !slices.Equal(batch.reads, []int{lead, len(patch) - lead}) || !bytes.Equal(check, patch) {
		t.Fatal("read crossed chunk boundary", batch.reads)
	}
	want(t, s.Mount(d, make([]byte, StoreMemory(StoreChunks(d.Sectors())))), OK)
	if s.BatchIO {
		t.Fatal("large transfers stayed enabled across mounts")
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
	v.BatchIO = true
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
	check := make([]byte, len(patch))
	nread, why := v.ReadBuffer(e.Number, MaxSize, check)
	want(t, why, OK)
	if nread != len(check) || !bytes.Equal(check, patch) {
		t.Fatal("read through a separate store", nread)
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

// A native volume has copy-on-write at two levels. Interrupt a batched
// rewrite while both its data and its metadata can still share outer
// chunks with a clone. Each recovery starts with new maps and tables.
func TestBatchRecoveryWithClone(t *testing.T) {
	d := newFlaky(16)
	want(t, new(Store).Format(d), OK)
	batch := &batchDisk{Device: d}
	s := mountStore(t, batch)
	want(t, s.Create([]byte("home"), DiskVolume, Sectors*block.SectorSize), OK)
	disk := func(name string) *storeDisk {
		return &storeDisk{s: s, h: *openStore(t, s, name)}
	}
	want(t, Format(disk("home")), OK)
	v := new(Volume)
	want(t, mount(v, disk("home")), OK)
	name := []byte("saved")
	before := noise(MaxOverwrite+2*MaxSize, 17)
	want(t, v.Write(name, before, false), OK)
	free := v.FreeBytes()
	e, why := v.Stat(name)
	want(t, why, OK)
	want(t, s.Clone([]byte("home"), []byte("clone")), OK)
	want(t, s.Flush(), OK)
	initial := d.durable
	const at = MaxSize
	patch := noise(MaxOverwrite, 29)
	after := bytes.Clone(before)
	copy(after[at:], patch)
	old := before[at : at+len(patch)]
	rng := rand.New(rand.NewPCG(120, 6))
	for cut := 1; cut < 512; cut++ {
		d.durable = maps.Clone(initial)
		s = mountStore(t, batch)
		want(t, mount(v, disk("home")), OK)
		s.BatchIO, v.BatchIO = true, true
		batch.requests = nil
		d.budget = cut
		result := v.RewriteCached(e.Number, at, patch, e.Size, 12, old)
		if result != OK && result != IOError {
			t.Fatal("unexpected rewrite result", cut, result)
		}
		d.powerCycle(rng)

		s = mountStore(t, batch)
		audit(t, s)
		for _, volume := range []string{"clone", "home"} {
			want(t, mount(v, disk(volume)), OK)
			want(t, v.Verify(name), OK)
			data, r := read(v, string(name))
			want(t, r, OK)
			original := bytes.Equal(data, before)
			changed := bytes.Equal(data, after)
			if v.Damaged() || v.ReadOnly() || v.FreeBytes() != free ||
				volume == "clone" && !original ||
				volume == "home" && !changed && (!original || result == OK) {
				t.Fatal("failed recovery", volume, cut, result)
			}
		}
		if result == OK {
			if len(batch.requests) < 2 {
				t.Fatal("test did not exercise large writes", batch.requests)
			}
			return
		}
	}
	t.Fatal("write never completed")
}

// Only a mount's stable, in-bounds buffer can take the direct path.
// Check data on both sides of a new extent and on the last sector.
func TestBatchRead(t *testing.T) {
	v, base := small(t)
	name := []byte("read")
	body := noise(2*block.MaxBatch+189, 97)
	want(t, v.Write(name, body, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	d := &batchDisk{Device: base}
	want(t, mount(v, d), OK)
	check := func(at uint64, length int, direct bool, requests ...int) {
		t.Helper()
		d.reads = nil
		dst := bytes.Repeat([]byte{0xba}, length+2)
		expected := bytes.Clone(dst)
		start := min(at, uint64(len(body)))
		size := copy(expected[1:1+length], body[start:])
		read := v.ReadBytes
		if direct {
			read = v.ReadBuffer
		}
		n, why := read(e.Number, at, dst[1:1+length])
		want(t, why, OK)
		if n != size || !bytes.Equal(dst, expected) || !slices.Equal(d.reads, requests) {
			t.Fatalf("offset %d, read %d of %d, requests %v, want %v", at, n, size, d.reads, requests)
		}
	}
	const large = block.MaxBatch
	check(0, large, true)
	v.BatchIO = true
	check(0, large, false)
	check(block.SectorSize, large, true, large)
	check(1, large, true)
	check(0, large-1, true)
	check(2*large, block.SectorSize, true)
	check(uint64(len(body)), block.SectorSize, true)
	check(^uint64(0), large, true)
	check(0, 0, true)
	base.failAt = base.steps + 2
	if got, why := v.ReadBuffer(e.Number, 0, make([]byte, large)); why != IOError || got != 0 || base.steps != base.failAt || v.Damaged() {
		t.Fatal("failed batch reported data, retried or damaged the mount", got, why)
	}
	check(0, large, true, large)
	patch := noise(MaxSize, 102)
	want(t, v.Rewrite(e.Number, MaxSize, patch, e.Size, 1), OK)
	copy(body[MaxSize:], patch)
	base.ro = true
	want(t, mount(v, d), OK)
	if v.BatchIO || !v.ReadOnly() {
		t.Fatal("wrong read-only mount flags")
	}
	v.BatchIO = true
	check(0, large, true, large-2*MaxSize)
	check(large, large, true, large)
	check(large+block.SectorSize, large, true)
}

// Start on both sides of sector, block and staging boundaries. A
// header in the old final sector must survive the new, unaligned tail.
func TestAppendBatch(t *testing.T) {
	for _, start := range []int{0, 1, block.SectorSize - 1, block.SectorSize, BlockSize - 1, MaxSize - 1, MaxSize + 37} {
		v, base := small(t)
		d := &measuredDisk{memoryDisk: base}
		batch := &batchDisk{Device: d}
		want(t, mount(v, batch), OK)
		v.BatchIO = true
		name := []byte("journal")
		data := noise(start+MaxOverwrite-41, 77)
		want(t, v.Write(name, data[:start], false), OK)
		e, r := v.Stat(name)
		want(t, r, OK)
		d.flushes = 0
		want(t, v.RewriteCached(e.Number, e.Size, data[start:], uint64(len(data)), 12, nil), OK)
		if len(batch.requests) == 0 || d.flushes != 2 {
			t.Fatal(start, batch.requests, d.flushes)
		}
		want(t, mount(v, d), OK)
		want(t, v.Verify(name), OK)
		content(t, v, string(name), data)
	}
}

// Cut power across an append that starts inside a sector and crosses
// a store chunk. Lose a subset of each unflushed transfer. Either the
// original length or the entire new range must survive.
func TestAppendBatchRecovery(t *testing.T) {
	mem := newFlaky(8)
	want(t, Format(mem), OK)
	want(t, new(Store).Format(mem), OK)
	disk := &batchDisk{Device: mem}
	fillHome(t, disk)
	v := privateFiles(t, disk)
	name := []byte("journal")
	data := noise(2*ChunkSize+17, 132)
	before := data[:ChunkSize-37]
	want(t, v.Write(name, before, false), OK)
	e, why := v.Stat(name)
	want(t, why, OK)
	initial := mem.durable
	rng := rand.New(rand.NewPCG(19, 92))
	for cut := 1; cut <= 128; cut++ {
		mem.durable = maps.Clone(initial)
		v = privateFiles(t, disk)
		mem.budget = cut
		result := v.RewriteCached(e.Number, e.Size, data[len(before):], uint64(len(data)), 9, nil)
		if result != OK && result != IOError {
			t.Fatal("unexpected append result", cut, result)
		}
		mem.powerCycle(rng)
		want(t, mount(v, disk), OK)
		want(t, v.Verify(name), OK)
		got, r := read(v, string(name))
		want(t, r, OK)
		if v.Damaged() || v.ReadOnly() || !bytes.Equal(got, data) && (result == OK || !bytes.Equal(got, before)) {
			t.Fatal("incomplete append after recovery", cut, result, len(got))
		}
		if result == OK {
			return
		}
	}
	t.Fatal("append never finished")
}
