package media

import (
	"slices"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Compare the fast encoders with individually packing the same keys and
// values, including records preceding a run, the last fit and overflow.
func TestAPFSPackEquivalence(t *testing.T) {
	e := new(apEdit)
	for i := range 160 {
		e.refs[i] = apRef{mix(uint64(i)) & apMask, uint64(i + 1), uint64(i + 16)}
		s := apSlot{uint32(i * 90), 16, 24}
		if i%17 == 0 {
			s.key, s.val = 13, 18
		}
		if i%23 == 1 {
			s.key, s.val = 8, 72
		}
		e.files.slots[i] = s
		for j := range 90 {
			e.files.data[i*90+j] = byte(mix(uint64(i*90 + j)))
		}
	}
	for _, sub := range []uint32{apFiles, apRefs} {
		for _, root := range []bool{false, true} {
			for _, start := range []int{0, 7, 18} {
				for n := 0; n <= 128; n++ {
					var a, b [pageSize]byte
					got := apNewPack(a[:], sub, root, true, n)
					want := apNewPack(b[:], sub, root, true, n)
					ok := got.records(e, sub, start, start+n)
					valid := true
					for i := start; i < start+n && valid; i++ {
						if sub == apFiles {
							valid = want.add(e.files.item(i))
						} else {
							var k [8]byte
							var val [20]byte
							ref := e.refs[i]
							put64(k[:], 2<<60|ref.at)
							put64(val[:], 1<<60|ref.blocks)
							put64(val[8:], ref.owner)
							put32(val[16:], 1)
							valid = want.add(k[:], val[:])
						}
					}
					if ok != valid {
						t.Fatal("capacity", sub, root, start, n)
					}
					if ok {
						got.close(uint64(n), 1, 16, 72)
						want.close(uint64(n), 1, 16, 72)
						if a != b {
							t.Fatal("record encoding", sub, root, start, n)
						}
					}
				}
			}
		}
	}
}

func TestAPFSCheckpointExpiry(t *testing.T) {
	base, d, name, _ := fragmentedAPFS(t)
	e := &base.ap.edit
	if !base.apCheckpointCached(e.checkedRevision) {
		t.Fatal("checkpoint didn't fit in cache")
	}
	objects := []uint64{base.ap.checkpoint, 1 + uint64(u32(e.nx[136:])), base.ap.space,
		u64(e.cp[112:]), u64(e.cp[152:]), u64(e.cp[192:]), u64(e.vol[152:]), u64(e.sm[2568:])}
	objects = append(objects, e.metadata[:e.nmeta]...)
	raw := []uint64{u64(e.sm[168:]) + uint64(u16(e.sm[2528:])), u64(e.cib[64:])}
	v := new(Volume)
	for i, at := range append(objects, raw...) {
		*v = *base
		p := v.cached(at * pageSize)
		if p == nil {
			t.Fatal("missing block", at)
		}
		v.evict(p)
		if v.apCheckpointCached(e.checkedRevision) {
			t.Fatal("evicted block trusted", at)
		}
		p = v.get(at * pageSize)
		if p == nil {
			t.Fatal("reload", at)
		}
		if i < len(objects) {
			p.verified = u64(p.data[:]) == apCheck(p.data[:])
			if !p.verified {
				t.Fatal("invalid original", at)
			}
		}
		if v.apCheckpointCached(e.checkedRevision) {
			t.Fatal("reloaded block trusted", at)
		}
		// Every checksum and every bitmap bit must still be checked
		// after a reload, even if all the other inputs are present.
		v.evict(p)
		before := d.writes
		d.data[at*pageSize+173] ^= 1
		_, r := v.HostIO(fs.HostWrite, name, 5, []byte("reject"), testTime)
		d.data[at*pageSize+173] ^= 1
		if r != fs.BadData && r != fs.Corrupt || !v.ReadOnly() || d.writes != before {
			t.Fatal("failed to reject changed block", at, r, d.writes-before)
		}
	}
}

// Each iteration compares the retained state and a fresh parse of the
// *same* on-disk generation. Covers free-queue aging and ring wraparound,
// interleaved partial updates and growth of a fragmented file.
func TestAPFSCheckpointState(t *testing.T) {
	v, _, name, _ := fragmentedAPFS(t)
	hot, cold := new(Volume), new(Volume)
	hits := 0
	for i := range 170 {
		if v.apCheckpointCached(v.ap.edit.checkedRevision) {
			hits++
			*hot = *v
			*cold = *v
			cold.invalidate()
			if a, b := hot.apPrepare(), cold.apPrepare(); a != fs.OK || b != fs.OK {
				t.Fatal("prepare", i, a, b)
			}
			h, c := &hot.ap.edit, &cold.ap.edit
			if h.checkedRevision != 0 || h.ip != c.ip || h.sm != c.sm || h.nx != c.nx || h.vol != c.vol || h.cp != c.cp ||
				!slices.Equal(hot.zones.spans[:hot.zones.n], cold.zones.spans[:cold.zones.n]) ||
				!slices.Equal(h.retired[:h.nretired], c.retired[:c.nretired]) {
				t.Fatal("checkpoint", i)
			}
			for _, pair := range [][2]*apQueue{{&h.main, &c.main}, {&h.pool, &c.pool}, {&h.drop, &c.drop}, {&h.dropIP, &c.dropIP}} {
				a, b := pair[0], pair[1]
				if !slices.Equal(a.ranges[:a.n], b.ranges[:b.n]) {
					t.Fatal("queue", i)
				}
			}
		}
		var buf [pageSize]byte
		put64(buf[:], uint64(i))
		off, op := mix(uint64(i))%(4<<20-pageSize), uint64(fs.HostWrite)
		if i%3 == 1 {
			off = off / pageSize * pageSize
		}
		if i%11 == 0 {
			op, off = fs.HostAppend, 0
		}
		if n, r := v.HostIO(op, name, off, buf[:], testTime+uint64(i)); n != len(buf) || r != fs.OK {
			t.Fatal(i, n, r)
		}
	}
	if hits < 150 {
		t.Fatal("unexpected misses", hits)
	}
}

func TestReservationRemoval(t *testing.T) {
	z := new(zones)
	for _, s := range []zone{{1, 3}, {5, 10}, {13, 20}} {
		if z.add(s.first, s.end-s.first) != fs.OK {
			t.Fatal(s)
		}
	}
	for _, q := range [][2]uint64{{0, 2}, {2, 2}, {3, 1}, {9, 7}, {20, 1}, {7, 0}, {7, ^uint64(0)}} {
		if z.remove(q[0], q[1]) != fs.Corrupt {
			t.Fatal("invalid removal", q)
		}
	}
	for _, s := range []zone{{6, 8}, {1, 3}, {13, 15}, {19, 20}} {
		if z.remove(s.first, s.end-s.first) != fs.OK {
			t.Fatal(s)
		}
	}
	if !slices.Equal(z.spans[:z.n], []zone{{5, 6}, {8, 10}, {15, 19}}) {
		t.Fatal(z.spans[:z.n])
	}
}
