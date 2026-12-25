package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

// RAMTest holds private copies of the pages touched by one workload.
// Each caller-provided slab holds 255 pairs of original and edited pages.
// A dry run fetches the originals. Resetting the edit flags makes exactly
// the same input available again with the physical device disconnected.
type RAMTest struct {
	volume Volume
	disk   replay
}

const (
	TestSlabs    = 8
	TestSlabSize = 2 << 20
	replayPair   = 16 + 2*pageSize
	pairsPerSlab = TestSlabSize / replayPair
)

type replay struct {
	source         block.Device
	first, sectors uint64
	slabs          [TestSlabs][]byte
	hash           [4096]uint16
	used           int
	full           bool
}

func (r *replay) Sectors() uint64                   { return r.sectors }
func (r *replay) ReadOnly() bool                    { return false }
func (r *replay) Flush() bool                       { return true }
func (r *replay) Read(at uint64, data []byte) bool  { return r.transfer(at, data, false) }
func (r *replay) Write(at uint64, data []byte) bool { return r.transfer(at, data, true) }

func (r *replay) pair(i int) []byte {
	return r.slabs[i/pairsPerSlab][i%pairsPerSlab*replayPair:][:replayPair]
}

func (r *replay) page(at uint64, write, overwrite bool) []byte {
	slot := int(mix(at) % uint64(len(r.hash)))
	for {
		id := int(r.hash[slot])
		var p []byte
		if id == 0 {
			if r.source == nil || r.used == len(r.slabs)*pairsPerSlab {
				r.full = true
				return nil
			}
			p = r.pair(r.used)
			put64(p, at)
			// A whole page first touched by an overwrite needs no
			// original. Refuse a divergent replay that tries to read it.
			p[8], p[9] = 0, 0
			if !overwrite {
				n := min(pageSize, (r.sectors-at)*sector)
				if !r.source.Read(r.first+at, p[16:16+n]) {
					return nil
				}
				p[9] = 1
			}
			r.used++
			r.hash[slot] = uint16(r.used)
		} else {
			p = r.pair(id - 1)
			if u64(p) != at {
				slot = (slot + 1) % len(r.hash)
				continue
			}
		}
		if p[8] == 0 && !overwrite && p[9] == 0 {
			r.full = true
			return nil
		}
		if write && p[8] == 0 {
			if !overwrite {
				copy(p[16+pageSize:], p[16:16+pageSize])
			}
			p[8] = 1
		}
		if p[8] == 0 {
			return p[16 : 16+pageSize]
		}
		return p[16+pageSize:]
	}
}

func (r *replay) transfer(at uint64, b []byte, write bool) bool {
	if !block.Valid(r.sectors, at, len(b)) {
		return false
	}
	for len(b) > 0 {
		base := at &^ (pageSize/sector - 1)
		p := r.page(base, write, write && at == base && len(b) >= pageSize)
		if p == nil {
			return false
		}
		p = p[(at-base)*sector:]
		n := min(len(p), len(b))
		if write {
			copy(p, b[:n])
		} else {
			copy(b, p[:n])
		}
		at += uint64(n / sector)
		b = b[n:]
	}
	return true
}

// Measure runs the same file test without any writes or flushes to the
// source device. Refuse to mix device reads into the timed RAM pass.
func (ram *RAMTest) Measure(src *Volume, slabs [TestSlabs][]byte, mib, now uint64, clock func() uint64, report func(Sample)) fs.Result {
	// A read-only source is fine. The private mount independently
	// requires a clean filesystem and a supported writable layout.
	if src.Damaged() {
		return fs.ReadOnly
	}
	if clock == nil {
		return fs.Unsupported
	}
	if mib == 0 || mib > 4 {
		return fs.TooLarge
	}
	for _, b := range slabs {
		if len(b) < TestSlabSize {
			return fs.NoSpace
		}
	}
	part := src.part
	d := &ram.disk
	*d = replay{source: src.disk, first: part.First, sectors: part.Sectors, slabs: slabs}
	part.First = 0
	for pass := range 2 {
		ram.volume = Volume{}
		r := ram.volume.Mount(d, part, false)
		if r == fs.OK && ram.volume.id != src.id {
			r = fs.OtherDisk
		}
		if r == fs.OK {
			if pass == 0 {
				r, _ = ram.volume.Measure(mib, now, func() uint64 { return 0 }, nil)
			} else {
				r, _ = ram.volume.Measure(mib, now, clock, report)
			}
		}
		d.source = nil
		if d.full {
			return fs.TooLarge
		}
		if r != fs.OK {
			return r
		}
		if pass == 0 {
			for i := range d.used {
				d.pair(i)[8] = 0
			}
		}
	}
	return fs.OK
}
