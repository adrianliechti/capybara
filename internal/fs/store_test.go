package fs

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

// flaky loses what was not flushed when the power fails: any subset of the
// sectors written since the last flush survives.
type flaky struct {
	sectors uint64
	durable map[uint64][block.SectorSize]byte
	pending map[uint64][block.SectorSize]byte
	budget  int // requests until the power fails
	hiccup  int // requests until one fails, but may have been done in part
	random  *rand.Rand
	written int // bytes
}

func newFlaky(chunks int) *flaky {
	return &flaky{
		sectors: dataSector + uint64(chunks)*chunkSectors, budget: -1, hiccup: -1,
		durable: map[uint64][block.SectorSize]byte{}, pending: map[uint64][block.SectorSize]byte{},
	}
}

func (d *flaky) alive() bool {
	if d.budget == 0 {
		return false
	}
	d.budget--
	d.hiccup--
	return d.hiccup != 0
}
func (d *flaky) Sectors() uint64 { return d.sectors }
func (d *flaky) ReadOnly() bool  { return false }
func (d *flaky) Read(sector uint64, b []byte) bool {
	if !block.Valid(d.sectors, sector, len(b)) {
		return false
	}
	for ; len(b) > 0; sector, b = sector+1, b[block.SectorSize:] {
		data, ok := d.pending[sector]
		if !ok {
			data = d.durable[sector]
		}
		copy(b, data[:])
	}
	return true
}
func (d *flaky) Write(sector uint64, b []byte) bool {
	if !block.Valid(d.sectors, sector, len(b)) {
		return false
	}
	ok := d.alive()
	if !ok && d.budget == 0 {
		return false
	}
	d.written += len(b)
	for ; len(b) > 0; sector, b = sector+1, b[block.SectorSize:] {
		if !ok && d.random.IntN(2) == 0 {
			continue
		}
		data := [block.SectorSize]byte(b)
		if data == [block.SectorSize]byte{} && d.pending[sector] == data && d.durable[sector] == data {
			continue // which saves memory
		}
		d.pending[sector] = data
	}
	return ok
}
func (d *flaky) Flush() bool {
	if !d.alive() {
		if d.budget != 0 {
			d.lose(d.random)
		}
		return false
	}
	for sector, data := range d.pending {
		d.durable[sector] = data
	}
	clear(d.pending)
	return true
}
func (d *flaky) powerCycle(r *rand.Rand) {
	d.lose(r)
	d.budget, d.hiccup = -1, -1
}
func (d *flaky) lose(r *rand.Rand) {
	for sector, data := range d.pending {
		if r.IntN(2) == 0 {
			d.durable[sector] = data
		}
	}
	clear(d.pending)
}

func mountStore(t *testing.T, d block.Device) *Store {
	t.Helper()
	s := new(Store)
	if err := s.Mount(d, make([]byte, StoreMemory(StoreChunks(d.Sectors())))); err != OK {
		t.Fatal(err)
	}
	return s
}

func openStore(t *testing.T, s *Store, name string) *Handle {
	t.Helper()
	i, err := s.Find([]byte(name))
	if err != OK {
		t.Fatal(name, err)
	}
	_, _, size, _ := s.Volume(i)
	h := new(Handle)
	if err := s.Open(h, i, make([]uint32, TableSize(size))); err != OK {
		t.Fatal(err)
	}
	return h
}

func TestStoreCanCreate(t *testing.T) {
	d := newFlaky(4)
	s := new(Store)
	if err := s.Format(d); err != OK {
		t.Fatal(err)
	}
	s = mountStore(t, d)
	before := d.written
	for _, tc := range []struct {
		count int
		gib   uint64
		want  Result
	}{
		{4, 4, OK}, {5, 4, NoSpace}, {2, 256, OK}, {2, 257, OK},
		{3, 257, NoSpace}, {MaxVolumes + 1, 4, Full}, {1, 1025, TooLarge},
	} {
		if got := s.CanCreate(tc.count, tc.gib<<30); got != tc.want {
			t.Errorf("%d x %d GiB: got %v, want %v", tc.count, tc.gib, got, tc.want)
		}
	}
	if d.written != before || s.Free() != 4*ChunkSize {
		t.Fatal("checking capacity changed the store")
	}
	s.readOnly = true
	if got := s.CanCreate(1, 4<<30); got != ReadOnly {
		t.Fatal(got)
	}
}

func TestStore(t *testing.T) {
	d := newFlaky(6) // two for maps
	s := new(Store)
	if err := s.Mount(d, make([]byte, StoreMemory(StoreChunks(d.Sectors())))); err != Corrupt {
		t.Fatal("mounted an empty disk", err)
	}
	if err := s.Format(d); err != OK {
		t.Fatal(err)
	}
	s = mountStore(t, d)
	check := func(got, want Result) {
		t.Helper()
		if got != want {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check(s.Create([]byte("a"), DiskVolume, 100*ChunkSize), OK) // larger than the disk
	check(s.Create([]byte("a"), DiskVolume, ChunkSize), Exists)
	check(s.Create([]byte("a/b"), DiskVolume, ChunkSize), BadName)
	check(s.Create([]byte("img"), ImageVolume, 1000), OK)
	check(s.Grow([]byte("img"), 2*ChunkSize), BadName)
	a := openStore(t, s, "a")
	one := bytes.Repeat([]byte{1}, 3*block.SectorSize)
	check(s.Write(a, 5*ChunkSize-block.SectorSize, one), OK) // two chunks
	check(s.Write(a, 1, one), IOError)
	check(s.Write(a, 100*ChunkSize-block.SectorSize, one), IOError)
	check(s.Read(a, ^uint64(0)-511, one[:512]), IOError)
	if s.Free() != 2*ChunkSize {
		t.Fatal(s.Free())
	}
	check(s.Flush(), OK)
	s = mountStore(t, d)
	a = openStore(t, s, "a")
	got := make([]byte, 5*block.SectorSize)
	check(s.Read(a, 5*ChunkSize-2*block.SectorSize, got), OK)
	if want := append(append(make([]byte, 512), one...), make([]byte, 512)...); !bytes.Equal(got, want) {
		t.Fatal("wrong data")
	}
	check(s.Write(a, 0, one), OK)
	check(s.Write(a, ChunkSize, one), OK)
	check(s.Write(a, 2*ChunkSize, one), NoSpace)
	check(s.Discard(a, 512, 2*ChunkSize), OK) // contains one whole chunk
	check(s.Read(a, ChunkSize, got), OK)
	if !bytes.Equal(got, make([]byte, len(got))) || s.Free() != ChunkSize {
		t.Fatal("discarded data is still there")
	}
	check(s.Remove([]byte("a")), OK)
	if s.Free() != s.Total()-ChunkSize {
		t.Fatal("space is lost")
	}
	// The next owner of a chunk sees nothing of the previous one.
	check(s.Create([]byte("b"), DiskVolume, 4*ChunkSize), OK)
	b := openStore(t, s, "b")
	all := make([]byte, ChunkSize)
	for i := range uint64(4) {
		check(s.Write(b, i*ChunkSize+512, make([]byte, 512)), OK)
		check(s.Read(b, i*ChunkSize, all), OK)
		if !bytes.Equal(all, make([]byte, ChunkSize)) {
			t.Fatal("data of a deleted volume")
		}
	}
	check(s.Clear(b), OK)
	if s = mountStore(t, d); s.Free() != 4*ChunkSize {
		t.Fatal("cleared volume has space")
	}
}

// Data that arrives in order goes to the disk once, although nobody may see
// what a chunk had before. Everything else gets zeros in time.
func TestStoreWritesOnce(t *testing.T) {
	d := newFlaky(5)
	if err := new(Store).Format(d); err != OK {
		t.Fatal(err)
	}
	s := mountStore(t, d)
	for _, name := range []string{"old", "new"} {
		if err := s.Create([]byte(name), DiskVolume, 4*ChunkSize); err != OK {
			t.Fatal(err)
		}
		h := openStore(t, s, name)
		part := bytes.Repeat([]byte(name[:1]), block.MaxTransfer)
		before := d.written
		for at := uint64(0); at < 2*ChunkSize; at += block.MaxTransfer {
			if s.Write(h, at, part) != OK {
				t.Fatal("write")
			}
		}
		if n := d.written - before; n != 2*ChunkSize {
			t.Fatalf("%d bytes written for %d", n, 2*ChunkSize)
		}
		// Only the start of the third chunk, then something behind a gap.
		got, zeros := make([]byte, ChunkSize), make([]byte, ChunkSize)
		s.Write(h, 2*ChunkSize, part[:512])
		if s.Read(h, 2*ChunkSize, got) != OK || got[0] != name[0] || !bytes.Equal(got[512:], zeros[512:]) {
			t.Fatal("the rest of an open chunk is not empty")
		}
		s.Write(h, 2*ChunkSize+4096, part[:512])
		s.Write(h, 3*ChunkSize+1024, part[:512])
		want := append([]byte{}, zeros...)
		copy(want, part[:512])
		copy(want[4096:], part[:512])
		if s.Read(h, 2*ChunkSize, got) != OK || !bytes.Equal(got, want) {
			t.Fatal("wrong data around a gap")
		}
		if s.Flush() != OK {
			t.Fatal("flush")
		}
		s = mountStore(t, d)
		h = openStore(t, s, name)
		if s.Read(h, 2*ChunkSize, got) != OK || !bytes.Equal(got, want) {
			t.Fatal("wrong data after a flush")
		}
		if s.Read(h, 3*ChunkSize, got) != OK || got[1024] != name[0] || !bytes.Equal(got[:1024], zeros[:1024]) || !bytes.Equal(got[1536:], zeros[1536:]) {
			t.Fatal("wrong data in the last chunk")
		}
		if err := s.Remove([]byte(name)); err != OK {
			t.Fatal(err)
		}
	}
}

// audit compares what the store counts with all maps, after a flush.
func audit(t *testing.T, s *Store) {
	t.Helper()
	type holder struct {
		volumes []int
		place   int
	}
	held, taken := map[uint32]holder{}, 0
	for i := range MaxVolumes {
		name, _, size, used := s.Volume(i)
		if name == nil {
			continue
		}
		for at := 0; at < TableSize(size); at += mapPlaces {
			c := u32(s.table().entry(i).mapped(at))
			if _, twice := held[c]; twice {
				t.Fatalf("chunk %d has a map and something else", c)
			}
			held[c], taken = holder{[]int{mapUser}, -1}, taken+1
		}
		h := new(Handle)
		if err := s.Open(h, i, make([]uint32, TableSize(size))); err != OK {
			t.Fatal(err)
		}
		for place, c := range h.chunks {
			if c == 0 {
				continue
			}
			o, shared := held[c]
			if shared && (o.place != place || slices.Contains(o.volumes, i)) {
				t.Fatalf("chunk %d is at %d of volume %d and at %d of %v", c, place, i, o.place, o.volumes)
			}
			held[c] = holder{append(o.volumes, i), place}
			used -= ChunkSize
		}
		if used != 0 {
			t.Fatalf("%s: %d bytes of its use are wrong", name, int64(used))
		}
	}
	for c, o := range held {
		x := 0
		for _, i := range o.volumes {
			x ^= i
		}
		if s.count(c) != len(o.volumes) || int(s.users[(c-1)*2+1]) != x {
			t.Fatalf("chunk %d has %d users, want %v", c, s.count(c), o.volumes)
		}
	}
	if want := s.Total() - uint64(len(held))*ChunkSize; s.Free() != want {
		t.Fatalf("%d MiB are free, want %d", s.Free()>>20, want>>20)
	}
	var alone [MaxVolumes]uint64
	s.Alone(&alone)
	for i := range MaxVolumes {
		common := uint64(0)
		for _, o := range held {
			if len(o.volumes) > 1 && slices.Contains(o.volumes, i) {
				common += ChunkSize
			}
		}
		if name, _, _, used := s.Volume(i); name != nil && (s.Common(i) != common || used-alone[i] != common) {
			t.Fatalf("%s has %d and %d in common, want %d", name, s.Common(i), used-alone[i], common)
		}
	}
}

func TestClone(t *testing.T) {
	d := newFlaky(12)
	want(t, new(Store).Format(d), OK)
	s := mountStore(t, d)
	expect := func(h *Handle, place int, first string) {
		t.Helper()
		got := make([]byte, ChunkSize)
		want(t, s.Read(h, uint64(place)*ChunkSize, got), OK)
		if string(got[:len(first)]) != first || !bytes.Equal(got[len(first):], make([]byte, ChunkSize-len(first))) {
			t.Fatalf("place %d has %q", place, got[:8])
		}
	}
	write := func(h *Handle, place int, text string) Result {
		b := make([]byte, block.SectorSize)
		copy(b, text)
		return s.Write(h, uint64(place)*ChunkSize, b)
	}
	free := func(chunks uint64) {
		t.Helper()
		if s.Free() != chunks*ChunkSize {
			t.Fatalf("%d chunks are free, want %d", s.Free()/ChunkSize, chunks)
		}
	}
	want(t, s.Create([]byte("a"), ImageVolume, 5*ChunkSize-100), OK)
	a := openStore(t, s, "a")
	for i := range 3 {
		want(t, write(a, i, "old"), OK)
	}
	free(8)
	want(t, s.Clone([]byte("a"), []byte("b")), OK)
	free(7) // a map and no data
	audit(t, s)
	for _, tc := range []struct {
		from, to string
		err      Result
	}{{"a", "b", Exists}, {"c", "d", NotFound}, {"a", "x/y", BadName}, {filesName, "c", NotFound}, {"a", filesName, BadName}} {
		want(t, s.Clone([]byte(tc.from), []byte(tc.to)), tc.err)
	}
	i, _ := s.Find([]byte("b"))
	if _, kind, size, used := s.Volume(i); kind != ImageVolume || size != a.Size() || used != 3*ChunkSize || s.Common(i) != used {
		t.Fatal(kind, size, used, s.Common(i))
	}
	b := openStore(t, s, "b")
	if a.ID() == b.ID() {
		t.Fatal("two volumes with one number")
	}

	// Each writes, and the other does not see it.
	want(t, write(a, 0, "new a"), OK)
	want(t, write(b, 1, "new b"), OK)
	want(t, write(b, 4, "far"), OK)
	want(t, s.Discard(b, 2*ChunkSize, ChunkSize), OK)
	free(4)
	for range 2 {
		for i, text := range []string{"new a", "old", "old", "", ""} {
			expect(a, i, text)
		}
		for i, text := range []string{"old", "new b", "", "", "far"} {
			expect(b, i, text)
		}
		audit(t, s)
		s = mountStore(t, d)
		a, b = openStore(t, s, "a"), openStore(t, s, "b")
	}
	// Nothing is shared now, so nothing gets copied.
	before := d.written
	want(t, write(a, 0, "again"), OK)
	if d.written != before+block.SectorSize {
		t.Fatal("copied a chunk that was not shared")
	}

	// A clone of a clone does not need the ones before it.
	want(t, s.Clone([]byte("b"), []byte("c")), OK)
	want(t, s.Clone([]byte("c"), []byte("d")), OK)
	free(2)
	want(t, s.Remove([]byte("b")), OK)
	want(t, s.Remove([]byte("c")), OK)
	free(4)
	audit(t, s)
	expect(openStore(t, s, "d"), 1, "new b")

	// Without space only the write to a shared chunk fails.
	want(t, s.Clone([]byte("a"), []byte("e")), OK)
	e := openStore(t, s, "e")
	want(t, write(a, 3, "x"), OK)
	want(t, write(a, 4, "y"), OK)
	want(t, write(a, 0, "last"), OK)
	free(0)
	want(t, write(e, 0, "alone"), OK) // which a shared until its last write
	want(t, write(a, 1, "none"), NoSpace)
	want(t, s.Clone([]byte("a"), []byte("f")), NoSpace)
	expect(a, 1, "old")
	expect(e, 0, "alone")
	expect(a, 0, "last")
	audit(t, s)
	want(t, s.Remove([]byte("e")), OK)
	free(2)
	want(t, write(a, 1, "fits"), OK)
	free(2)
	want(t, s.Remove([]byte("a")), OK)
	want(t, s.Remove([]byte("d")), OK)
	free(12)
}

// More changes than the store remembers, and a map of several chunks.
func TestLargeClone(t *testing.T) {
	d := newFlaky(1500)
	want(t, new(Store).Format(d), OK)
	s := mountStore(t, d)
	want(t, s.Create([]byte("a"), DiskVolume, 300<<30), OK)
	const n = 600
	place := func(i int) uint64 { return uint64(mapPlaces-n/2+i) * ChunkSize }
	fill := func(h *Handle, tag byte) {
		t.Helper()
		for i := range n {
			want(t, s.Write(h, place(i), bytes.Repeat([]byte{tag, byte(i)}, 256)), OK)
		}
	}
	check := func(name string, tag byte) {
		t.Helper()
		h := openStore(t, s, name)
		var b [block.SectorSize]byte
		for i := range n {
			want(t, s.Read(h, place(i), b[:]), OK)
			if b[0] != tag || b[1] != byte(i) {
				t.Fatalf("%s: %d has %v", name, i, b[:2])
			}
		}
	}
	a := openStore(t, s, "a")
	fill(a, 1)
	want(t, s.Clone([]byte("a"), []byte("b")), OK)
	fill(a, 2)
	check("a", 2) // as another handle sees it before the flush
	want(t, s.Flush(), OK)
	s = mountStore(t, d)
	audit(t, s)
	check("a", 2)
	check("b", 1)
	a = openStore(t, s, "a")
	want(t, s.Discard(a, place(10), (n-20)*ChunkSize), OK)
	audit(t, s)
	for i := range uint64(n) {
		if h := i < 10 || i >= n-10; s.Mapped(a, place(int(i))) != h {
			t.Fatalf("place %d is mapped: %v", i, !h)
		}
	}
	want(t, s.Clear(a), OK)
	s = mountStore(t, d)
	audit(t, s)
	check("b", 1)
	if want := s.Total() - (n+4)*ChunkSize; s.Free() != want {
		t.Fatal(s.Free(), want)
	}
}

// A map that points behind the end of the disk stops changes, not the kernel.
func TestDamagedMap(t *testing.T) {
	d := newFlaky(8)
	want(t, new(Store).Format(d), OK)
	s := mountStore(t, d)
	want(t, s.Create([]byte("a"), DiskVolume, 4*ChunkSize), OK)
	a, b := openStore(t, s, "a"), make([]byte, block.SectorSize)
	want(t, s.Write(a, 0, b), OK)
	want(t, s.Write(a, 3*ChunkSize, b), OK)
	want(t, s.Flush(), OK)
	d.sectors -= 6 * chunkSectors
	s = mountStore(t, d)
	a = openStore(t, s, "a")
	want(t, s.Read(a, 0, b), OK)
	want(t, s.Read(a, 3*ChunkSize, b), IOError)
	if s.Settled(a, 3*ChunkSize) || s.Shared(a, 3*ChunkSize) {
		t.Fatal("a chunk that is not there")
	}
	for _, err := range []Result{s.Write(a, 0, b), s.Discard(a, 0, ChunkSize), s.Remove([]byte("a")), s.Clone([]byte("a"), []byte("b")), s.Claim(a, 0)} {
		want(t, err, ReadOnly)
	}
}

// contents has what the sectors of a volume may have: serial numbers, or zero.
type contents map[uint64][]uint32

func (c contents) at(sector uint64) []uint32 {
	if v, ok := c[sector]; ok {
		return v
	}
	return []uint32{0}
}

// A modeled volume knows what a read may return now, and after a power loss.
type modeled struct {
	h         *Handle
	now, disk contents
}

// Cut the power after any request, or have one fail. Each volume then has what
// it flushed, or what it wrote later, but never anything of its clones or of
// deleted volumes. No space is lost.
func TestStorePowerLoss(t *testing.T) {
	for part := range uint64(8) {
		t.Run(fmt.Sprint(part), func(t *testing.T) {
			t.Parallel()
			for seed := range uint64(20) {
				storePowerLoss(t, part*1000+seed)
			}
		})
	}
}

func storePowerLoss(t *testing.T, seed uint64) {
	const places = 5
	names := []string{"red", "green", "blue", "white", "black"}
	r := rand.New(rand.NewPCG(seed, 7))
	d := newFlaky(10 + r.IntN(15))
	d.random = r
	want(t, new(Store).Format(d), OK)
	model := map[string]*modeled{}
	serial := uint32(0)
	for range 5 { // and go on after it
		s := mountStore(t, d)
		audit(t, s)
		for name, m := range model {
			m.h = openStore(t, s, name)
		}
		if r.IntN(3) == 0 {
			d.hiccup = 1 + r.IntN(300)
		} else {
			d.budget = 1 + r.IntN(400)
		}
		failed := false // then some space is in use until the next mount
		// What the last command created or removed may be there or not.
		var name string
		var before, after *modeled
		durable := func() {
			for _, m := range model {
				m.disk = maps.Clone(m.now)
			}
		}
		for steps := 0; steps < 400; steps++ {
			name = names[r.IntN(len(names))]
			before, after = model[name], model[name]
			m := before
			var err Result
			switch n := r.IntN(40); {
			case m == nil:
				if n < 20 && len(model) != 0 {
					from := slices.Sorted(maps.Keys(model))[r.IntN(len(model))]
					after = &modeled{now: maps.Clone(model[from].now)}
					err = s.Clone([]byte(from), []byte(name))
				} else {
					after = &modeled{now: contents{}}
					err = s.Create([]byte(name), DiskVolume, places*ChunkSize)
				}
				after.disk = maps.Clone(after.now)
				if err == OK {
					durable()
					after.h = openStore(t, s, name)
				}
			case n == 0:
				if err = s.Remove([]byte(name)); err == OK {
					durable()
				}
				after = nil
			case n < 4:
				if err = s.Flush(); err == OK {
					if durable(); !failed {
						audit(t, s)
					}
				}
			case n < 7:
				first := r.IntN(places)
				last := first + 1 + r.IntN(places-first)
				err = s.Discard(m.h, uint64(first)*ChunkSize, uint64(last-first)*ChunkSize)
				for _, c := range []contents{m.now, m.disk} {
					for k := range c {
						if at := int(k / chunkSectors); at >= first && at < last {
							if err == OK {
								delete(c, k)
							} else {
								c[k] = append(slices.Clone(c[k]), 0)
							}
						}
					}
				}
			case n < 10:
				sector := uint64(r.IntN(places)*chunkSectors + r.IntN(3))
				var b [block.SectorSize]byte
				if err = s.Read(m.h, sector*block.SectorSize, b[:]); err == OK && !slices.Contains(m.now.at(sector), u32(b[:])) {
					t.Fatalf("seed %d: %s has %d in sector %d, want %v", seed, name, u32(b[:]), sector, m.now.at(sector))
				}
			default:
				serial++
				sector := uint64(r.IntN(places)*chunkSectors + r.IntN(3))
				if r.IntN(4) == 0 && sector >= chunkSectors {
					sector -= 3 // which may cross into the next chunk
				}
				b := make([]byte, (1+r.IntN(4))*block.SectorSize)
				for i := range len(b) / block.SectorSize {
					put32(b[i*block.SectorSize:], serial)
				}
				err = s.Write(m.h, sector*block.SectorSize, b)
				for k := sector; k < sector+uint64(len(b)/block.SectorSize); k++ {
					m.disk[k] = append(slices.Clone(m.disk.at(k)), serial)
					if err == OK {
						m.now[k] = []uint32{serial}
					} else {
						m.now[k] = append(slices.Clone(m.now.at(k)), serial)
					}
				}
			}
			switch {
			case err == OK:
				if model[name] = after; after == nil {
					delete(model, name)
				}
			case err == NoSpace:
				if s.Free() != 0 {
					t.Fatalf("seed %d: no space with %d chunks", seed, s.Free()/ChunkSize)
				}
			case d.budget < 0 && d.hiccup <= 0 && !s.ReadOnly():
				failed = true
				continue // the store goes on after one failure
			case err != IOError && err != ReadOnly:
				t.Fatalf("seed %d: %v", seed, err)
			}
			if d.budget == 0 || s.ReadOnly() {
				break
			}
		}
		d.powerCycle(r)
		s = mountStore(t, d)
		audit(t, s)
		if before != after {
			if _, err := s.Find([]byte(name)); err == OK {
				model[name] = before
				if before == nil {
					model[name] = after
				}
			} else {
				delete(model, name)
			}
		}
		count := 0
		for i := range MaxVolumes {
			if name, _, _, _ := s.Volume(i); name != nil {
				count++
			}
		}
		if count != len(model) {
			t.Fatalf("seed %d: %d volumes, want %d", seed, count, len(model))
		}
		b := make([]byte, block.MaxTransfer)
		for name, m := range model {
			h := openStore(t, s, name)
			found := contents{}
			for at := uint64(0); at < places*ChunkSize; at += block.MaxTransfer {
				if !s.Mapped(h, at) {
					clear(b)
				} else if s.Read(h, at, b) != OK {
					t.Fatal("read")
				}
				for i := range uint64(block.MaxTransfer / block.SectorSize) {
					sector, got := at/block.SectorSize+i, u32(b[i*block.SectorSize:])
					if !slices.Contains(m.disk.at(sector), got) {
						t.Fatalf("seed %d: %s has %d in sector %d, want %v", seed, name, got, sector, m.disk.at(sector))
					}
					if got != 0 {
						found[sector] = []uint32{got}
					}
				}
			}
			m.now, m.disk = found, maps.Clone(found)
		}
	}
}

// The first write to a place takes a chunk, and later ones only the data.
func BenchmarkStoreWrite(b *testing.B) {
	const chunks = 256
	d := &memoryDisk{b: make([]byte, (dataSector+(chunks+4)*chunkSectors)*block.SectorSize)}
	if err := new(Store).Format(d); err != OK {
		b.Fatal(err)
	}
	part := make([]byte, 4096)
	for _, again := range []bool{false, true} {
		b.Run(map[bool]string{false: "new", true: "again"}[again], func(b *testing.B) {
			s := new(Store)
			if err := s.Mount(d, make([]byte, StoreMemory(chunks+4))); err != OK {
				b.Fatal(err)
			}
			s.Create([]byte("v"), DiskVolume, chunks*ChunkSize)
			i, _ := s.Find([]byte("v"))
			var h Handle
			if err := s.Open(&h, i, make([]uint32, chunks)); err != OK {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(part)))
			n := 0
			for b.Loop() {
				if n == chunks*ChunkSize/len(part) {
					n = 0
					if !again {
						b.StopTimer()
						s.Clear(&h)
						b.StartTimer()
					}
				}
				if s.Write(&h, uint64(n*len(part)), part) != OK {
					b.Fatal("write")
				}
				if n++; n%64 == 0 {
					s.Flush()
				}
			}
		})
	}
}

func TestPrivateCopies(t *testing.T) {
	d := newFlaky(12)
	want(t, new(Store).Format(d), OK)
	s := mountStore(t, d)
	name := []byte("database")
	stage := func() (int, *Handle) {
		t.Helper()
		i, err := s.Stage(name, DiskVolume, ChunkSize)
		want(t, err, OK)
		h := new(Handle)
		want(t, s.Open(h, i, make([]uint32, 1)), OK)
		return i, h
	}
	checkHidden := func(s *Store, i int) {
		t.Helper()
		if title, _, _, _ := s.Volume(i); title != nil {
			t.Fatal("listed an unfinished volume")
		}
		_, err := s.Find(name)
		want(t, err, NotFound)
	}
	free := s.Free()
	i, h := stage()
	data := bytes.Repeat([]byte{1}, 512)
	want(t, s.Write(h, 0, data), OK)
	want(t, s.Create(name, ImageVolume, 512), Exists)
	// An unrelated table commit must not publish the incoming data.
	want(t, s.Create([]byte("other"), DiskVolume, ChunkSize), OK)
	checkHidden(s, i)
	reopened := mountStore(t, d)
	checkHidden(reopened, i)
	if reopened.Free() != free-ChunkSize {
		t.Fatal("abandoned copy survived remount")
	}
	want(t, s.AbortCopy(i), OK)
	if s.Free() != free-ChunkSize {
		t.Fatal("abandoning a copy leaked space")
	}

	i, h = stage()
	want(t, s.Write(h, 0, data), OK)
	want(t, s.Publish(i), OK)
	want(t, s.AbortCopy(i), NotFound)
	s = mountStore(t, d)
	live := openStore(t, s, string(name))
	j, err := s.Snapshot(name)
	want(t, err, OK)
	var snapshot Handle
	want(t, s.Open(&snapshot, j, make([]uint32, 1)), OK)
	want(t, s.Publish(j), NotFound)
	want(t, s.Write(live, 0, make([]byte, 512)), OK)
	buf := make([]byte, 512)
	want(t, s.Read(&snapshot, 0, buf), OK)
	if !bytes.Equal(data, buf) {
		t.Fatal("snapshot changed during export")
	}
	want(t, s.AbortCopy(j), OK)
	if s.Free() != free-3*ChunkSize {
		t.Fatal("snapshot leaked space", s.Free())
	}
}

func TestPublishPowerLoss(t *testing.T) {
	for fail := 1; fail <= 12; fail++ {
		d := newFlaky(6)
		want(t, new(Store).Format(d), OK)
		s := mountStore(t, d)
		name := []byte("image")
		i, err := s.Stage(name, ImageVolume, 513)
		want(t, err, OK)
		var h Handle
		want(t, s.Open(&h, i, make([]uint32, 1)), OK)
		data := bytes.Repeat([]byte{2}, 1024)
		want(t, s.Write(&h, 0, data), OK)
		d.budget = fail
		s.Publish(i)
		d.powerCycle(rand.New(rand.NewPCG(uint64(fail), 42)))
		s = mountStore(t, d)
		if _, e := s.Find(name); e == OK {
			buf := make([]byte, len(data))
			want(t, s.Read(openStore(t, s, "image"), 0, buf), OK)
			if !bytes.Equal(buf, data) {
				t.Fatalf("published incomplete data after %d requests", fail)
			}
		} else if s.Free() != s.Total() {
			t.Fatalf("lost space after %d requests", fail)
		}
	}
}

func TestStoreGrowMap(t *testing.T) {
	// One chunk for the original map and just one more to cross 256 GiB.
	d := newFlaky(2)
	if err := new(Store).Format(d); err != OK {
		t.Fatal(err)
	}
	s := mountStore(t, d)
	name := []byte("data")
	if err := s.Create(name, DiskVolume, ChunkSize); err != OK {
		t.Fatal(err)
	}
	const boundary = mapPlaces * ChunkSize
	for _, size := range []uint64{boundary, boundary + ChunkSize, boundary + 2*ChunkSize} {
		if err := s.Grow(name, size); err != OK {
			t.Fatal(size, err)
		}
		s = mountStore(t, d)
		h := openStore(t, s, "data")
		if h.Size() != size || s.Mapped(h, size-1) {
			t.Fatalf("size %d, expected %d and a sparse tail", h.Size(), size)
		}
	}
	if s.Grow(name, 3*boundary) != NoSpace || s.Grow(name, MaxChunks*ChunkSize+1) != TooLarge {
		t.Fatal("accepted impossible growth")
	}
	if err := s.Grow(name, ChunkSize); err != OK || openStore(t, s, "data").Size() != boundary+2*ChunkSize {
		t.Fatal("volume shrank", err)
	}
	s.readOnly = true
	if err := s.Grow(name, boundary+3*ChunkSize); err != ReadOnly {
		t.Fatal(err)
	}
}

// A volume that has files of its own grows, at any point of a power failure.
func TestStoreGrow(t *testing.T) {
	const small, large = 12 << 20, 40 << 20
	name := []byte("home")
	data := bytes.Repeat([]byte("contents "), 20000)
	for budget := 0; ; budget++ {
		d := newFlaky(60)
		if err := new(Store).Format(d); err != OK {
			t.Fatal(err)
		}
		s := mountStore(t, d)
		if err := s.Create(name, DiskVolume, small); err != OK {
			t.Fatal(err)
		}
		inside := func(first bool) (*Volume, *storeDisk) {
			t.Helper()
			b := &storeDisk{s: s, h: *openStore(t, s, "home")}
			if first && (Format(b) != OK || new(Store).Format(b) != OK) {
				t.Fatal("format")
			}
			v, own := new(Volume), mountStore(t, b)
			n := StoreChunks(b.Sectors())
			if err := v.Mount(b, make([]byte, Memory)); err != OK {
				t.Fatal(err)
			}
			if err := v.Extend(own, make([]uint64, n*ExtendWords), make([]uint32, n)); err != OK {
				t.Fatal(err)
			}
			return v, b
		}
		v, b := inside(true)
		if err := v.Write([]byte("kept"), data[:MaxSize], false); err != OK {
			t.Fatal(err)
		}
		before := v.FreeBytes()
		b.Flush()
		d.budget = budget
		err := s.Grow(name, large)
		done := d.budget != 0
		d.budget = -1
		if !done {
			d.powerCycle(rand.New(rand.NewPCG(uint64(budget), 1)))
		}
		s = mountStore(t, d)
		i, _ := s.Find(name)
		_, _, size, _ := s.Volume(i)
		if size != small && size != large || done && (err != OK || size != large) {
			t.Fatalf("budget %d: %v, %d bytes", budget, err, size)
		}
		v, _ = inside(false)
		if got, err := v.Read([]byte("kept")); err != OK || !bytes.Equal(got, data[:MaxSize]) {
			t.Fatal("lost the file", err)
		}
		if size == large && v.FreeBytes() < before+large-small-ChunkSize {
			t.Fatalf("%d bytes free, %d before", v.FreeBytes(), before)
		}
		if done {
			return
		}
	}
}

type storeDisk struct {
	s *Store
	h Handle
}

func (d *storeDisk) Sectors() uint64 { return d.h.Size() / block.SectorSize }
func (d *storeDisk) ReadOnly() bool  { return false }
func (d *storeDisk) Read(at uint64, b []byte) bool {
	return d.s.Read(&d.h, at*block.SectorSize, b) == OK
}
func (d *storeDisk) Write(at uint64, b []byte) bool {
	return d.s.Write(&d.h, at*block.SectorSize, b) == OK
}
func (d *storeDisk) Flush() bool { return d.s.Flush() == OK }
