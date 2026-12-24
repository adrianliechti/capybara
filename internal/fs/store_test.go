package fs

import (
	"bytes"
	"math/rand/v2"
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
	written int // bytes
}

func newFlaky(chunks int) *flaky {
	return &flaky{
		sectors: dataSector + uint64(chunks)*chunkSectors, budget: -1,
		durable: map[uint64][block.SectorSize]byte{}, pending: map[uint64][block.SectorSize]byte{},
	}
}

func (d *flaky) alive() bool {
	if d.budget == 0 {
		return false
	}
	d.budget--
	return true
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
	if !block.Valid(d.sectors, sector, len(b)) || !d.alive() {
		return false
	}
	d.written += len(b)
	for ; len(b) > 0; sector, b = sector+1, b[block.SectorSize:] {
		d.pending[sector] = [block.SectorSize]byte(b)
	}
	return true
}
func (d *flaky) Flush() bool {
	if !d.alive() {
		return false
	}
	for sector, data := range d.pending {
		d.durable[sector] = data
	}
	clear(d.pending)
	return true
}
func (d *flaky) powerCycle(r *rand.Rand) {
	for sector, data := range d.pending {
		if r.IntN(2) == 0 {
			d.durable[sector] = data
		}
	}
	clear(d.pending)
	d.budget = -1
}

func mountStore(t *testing.T, d block.Device) *Store {
	t.Helper()
	s := new(Store)
	if err := s.Mount(d, make([]byte, block.MaxTransfer)); err != OK {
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

func TestStore(t *testing.T) {
	d := newFlaky(4)
	s := new(Store)
	if err := s.Mount(d, make([]byte, block.MaxTransfer)); err != Corrupt {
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
	check(s.Write(a, 2*ChunkSize, one), Full)
	check(s.Discard(a, 512, 2*ChunkSize), OK) // contains one whole chunk
	check(s.Read(a, ChunkSize, got), OK)
	if !bytes.Equal(got, make([]byte, len(got))) || s.Free() != ChunkSize {
		t.Fatal("discarded data is still there")
	}
	check(s.Remove([]byte("a")), OK)
	if s.Free() != s.Total() {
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
	if s = mountStore(t, d); s.Free() != s.Total() {
		t.Fatal("cleared volume has space")
	}
}

// Data that arrives in order goes to the disk once, although nobody may see
// what a chunk had before. Everything else gets zeros in time.
func TestStoreWritesOnce(t *testing.T) {
	d := newFlaky(4)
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

// Cut the power after any request. Each volume then has what it flushed, or
// what it wrote later, but never anything of another volume.
func TestStorePowerLoss(t *testing.T) {
	names := []string{"red", "green"}
	const chunks = 5
	for seed := range uint64(150) {
		r := rand.New(rand.NewPCG(seed, 7))
		d := newFlaky(chunks)
		if new(Store).Format(d) != OK {
			t.Fatal("format")
		}
		s := mountStore(t, d)
		// The first byte of a sector is its volume, the rest a serial number.
		type key struct {
			volume int
			sector uint64
		}
		flushed, written := map[key]uint32{}, map[key]map[uint32]bool{}
		handles := make([]*Handle, len(names))
		for i, name := range names {
			if s.Create([]byte(name), DiskVolume, chunks*ChunkSize) != OK {
				t.Fatal("create")
			}
			handles[i] = openStore(t, s, name)
		}
		latest := map[key]uint32{}
		d.budget = r.IntN(250)
		for serial := uint32(1); ; serial++ {
			v := r.IntN(len(names))
			var err Result
			switch n := r.IntN(12); {
			case n == 0: // any flush is for all volumes
				if err = s.Flush(); err == OK {
					clear(written)
					clear(flushed)
					for k, n := range latest {
						flushed[k] = n
					}
				}
			case n == 1:
				at := uint64(r.IntN(chunks))
				for k := range latest {
					if k.volume == v && k.sector/chunkSectors == at {
						if written[k] == nil {
							written[k] = map[uint32]bool{}
						}
						written[k][0] = true
						delete(latest, k)
					}
				}
				err = s.Discard(handles[v], at*ChunkSize, ChunkSize)
				if err == OK { // which flushes, if it freed anything
					for k := range flushed {
						if k.volume == v && k.sector/chunkSectors == at {
							delete(flushed, k)
							if written[k] == nil {
								written[k] = map[uint32]bool{}
							}
							written[k][0] = true
						}
					}
				}
			default:
				k := key{v, uint64(r.IntN(chunks))*chunkSectors + uint64(r.IntN(3))}
				var b [block.SectorSize]byte
				b[0] = byte(v + 1)
				put32(b[1:], serial)
				if err = s.Write(handles[v], k.sector*block.SectorSize, b[:]); err != Full {
					if written[k] == nil {
						written[k] = map[uint32]bool{}
					}
					written[k][serial] = true
					latest[k] = serial
				} else {
					err = OK
				}
			}
			if err != OK {
				break
			}
		}
		d.powerCycle(r)
		s = mountStore(t, d)
		for v, name := range names {
			h := openStore(t, s, name)
			for sector := uint64(0); sector < chunks*chunkSectors; sector++ {
				if sector%chunkSectors >= 4 {
					continue
				}
				var b [block.SectorSize]byte
				if s.Read(h, sector*block.SectorSize, b[:]) != OK {
					t.Fatal("read")
				}
				k, serial := key{v, sector}, u32(b[1:])
				if b[0] != 0 && int(b[0]) != v+1 {
					t.Fatalf("seed %d: %s has data of volume %d", seed, name, b[0])
				}
				if serial != flushed[k] && !written[k][serial] {
					t.Fatalf("seed %d: %s sector %d has %d, flushed %d, then %v", seed, name, sector, serial, flushed[k], written[k])
				}
			}
		}
	}
}
