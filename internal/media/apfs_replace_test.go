package media

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

func TestAPFSChecksum(t *testing.T) {
	const mod = uint64(0xffffffff)
	for _, size := range []int{4096, 8192, 16384} {
		b := make([]byte, size)
		for pass := range 5 {
			for pos := 8; pos < len(b); pos += 4 {
				x := uint32(mix(uint64(pos + pass*size)))
				if pass == 0 {
					x = 0
				}
				if pass == 1 {
					x = 0xffffffff
				}
				binary.LittleEndian.PutUint32(b[pos:], x)
			}
			binary.LittleEndian.PutUint64(b, apCheck(b))
			var a, z uint64
			for pos := 8; pos < len(b)+8; pos += 4 {
				a = (a + uint64(binary.LittleEndian.Uint32(b[pos%size:]))) % mod
				z = (z + a) % mod
			}
			if a != 0 || z != 0 {
				t.Fatalf("Fletcher residue at %d/%d = %d,%d", size, pass, a, z)
			}
		}
	}
}

func TestAPFSRefOrder(t *testing.T) {
	e := new(apEdit)
	for _, n := range []int{0, 1, 2, 3, 11, 110, 163, 997, len(e.refs)} {
		for bits := range []int{0, 1, 2, 3} {
			mask := [...]uint64{7, 65535, 0xff0000000000ff, apMask}[bits]
			e.nref = n
			var original [len(e.refs)]apRef
			for i := range n {
				at := mix(uint64(i)) & mask
				original[i] = apRef{at, 1 + uint64(i%115), uint64(i)}
			}
			copy(e.refs[:n], original[:n])
			e.sortRefs()
			var seen [len(e.refs)]bool
			for i, ref := range e.refs[:n] {
				if ref.owner >= uint64(n) || seen[ref.owner] || original[ref.owner] != ref || i > 0 && e.refs[i-1].at > ref.at {
					t.Fatal("bad order or lost reference", n, mask, i, ref)
				}
				seen[ref.owner] = true
			}
		}
	}
}

// Populate both trees past their first few splits. Keep a byte-slice
// model and the actual committed mount, including its warm leaf layout.
func fragmentedAPFS(t *testing.T) (*Volume, *image, []byte, []byte) {
	t.Helper()
	d := fixture(t, "APFS")
	v := mount(t, d, "APFS")
	name := []byte("fragmented")
	model := make([]byte, 4<<20)
	for i := 0; i < len(model); i += 64 << 10 {
		for j := 0; j < 64<<10; j++ {
			model[i+j] = byte(j ^ i>>16)
		}
		op := uint64(fs.HostAppend)
		if i == 0 {
			op = fs.HostCreate
		}
		if n, r := v.HostIO(op, name, 0, model[i:i+64<<10], testTime); n != 64<<10 || r != fs.OK {
			t.Fatal("append", i, n, r)
		}
	}
	for i := range 190 {
		pos := (1 + i*5) * pageSize
		b := model[pos : pos+pageSize]
		for j := range b {
			b[j] ^= byte(i + 1)
		}
		if n, r := v.HostIO(fs.HostWrite, name, uint64(pos), b, testTime+uint64(i)); n != len(b) || r != fs.OK {
			t.Fatal("replace", i, n, r)
		}
	}
	e := &v.ap.edit
	if e.catalog.n < 3 || e.physical.n < 3 || !e.replaced || !v.apCatalogCached(e.checkedRevision) {
		t.Fatal("expected hot multi-leaf trees", e.catalog.n, e.physical.n, e.nmeta, e.checkedRevision)
	}
	return v, d, name, model
}

func TestAPFSSharedLeafCommit(t *testing.T) {
	if testing.Short() {
		t.Skip("every sector of a fragmented overwrite")
	}
	v, img, name, model := fragmentedAPFS(t)
	part := v.Part()
	// Split the middle of an existing run. Preserve both neighbours.
	const pos = 503*pageSize + 37
	change := bytes.Repeat([]byte("patch"), 637)
	off := pos - 2*pageSize - 37
	old := model[off : off+5*pageSize]
	next := bytes.Clone(old)
	copy(next[pos-off:], change)
	before := new(Volume)
	*before = *v
	d := &powerCut{image: img, before: map[uint64][sector]byte{}, cut: 1 << 30}
	attempt := func() fs.Result {
		*v = *before
		v.disk = d
		_, r := v.HostIO(fs.HostWrite, name, pos, change, testTime+881)
		return r
	}
	if r := attempt(); r != fs.OK {
		t.Fatal(r)
	}
	if !v.ap.edit.replaced || v.ap.xid != before.ap.xid+1 {
		t.Fatal("missed incremental path")
	}
	shared := 0
	for _, at := range before.ap.edit.metadata[:before.ap.edit.nmeta] {
		for _, current := range v.ap.edit.metadata[:v.ap.edit.nmeta] {
			if at == current {
				shared++
				for i := range uint64(pageSize / sector) {
					if _, overwritten := d.before[at*(pageSize/sector)+i]; overwritten {
						t.Fatal("overwrote a shared leaf", at)
					}
				}
			}
		}
	}
	if shared < 2 || d.steps != len(d.before)+2 {
		t.Fatalf("shared %d leaves, %d sectors in %d steps", shared, len(d.before), d.steps)
	}
	check := func(wantNew bool) {
		t.Helper()
		*v = Volume{}
		if r := v.Mount(img, part, false); r != fs.OK || v.ReadOnly() {
			t.Fatal("lost checkpoint", d.cut, d.tear, r)
		}
		want := old
		if v.ap.xid == before.ap.xid+1 {
			want = next
		} else if wantNew || v.ap.xid != before.ap.xid {
			t.Fatal("wrong checkpoint", d.cut, d.tear, v.ap.xid)
		}
		b := make([]byte, len(want))
		if n, r := v.HostIO(fs.HostRead, name, uint64(off), b, 0); r != fs.OK || n != len(b) || !bytes.Equal(want, b) {
			t.Fatal("partial update", d.cut, d.tear, n, r)
		}
	}
	check(true)
	steps := d.steps
	d.restore()
	for _, tear := range []int{0, 137, sector - 2} {
		for cut := 1; cut <= steps; cut++ {
			d.cut, d.tear = cut, tear
			if r := attempt(); r != fs.IOError || !v.Damaged() || !v.ReadOnly() || v.ap.edit.checkedRevision != 0 {
				t.Fatal("failed commit left a writable cache", tear, cut, r)
			}
			check(false)
			d.restore()
		}
	}
	t.Logf("shared %d leaves, checked %d interruptions", shared, steps*3)
}

func TestAPFSFragmentedOverwrites(t *testing.T) {
	if testing.Short() {
		t.Skip("long fragmented overwrite sequence")
	}
	v, img, name, model := fragmentedAPFS(t)
	cold := new(Volume)
	for i := range 1500 {
		at := int(mix(uint64(i+232)) % uint64(len(model)-3*pageSize))
		n := 1 + int(mix(uint64(i+677))%(3*pageSize))
		if i%3 == 0 {
			at, n = at/pageSize*pageSize, pageSize
		}
		b := model[at : at+n]
		for j := range b {
			b[j] ^= byte(1 + i%251)
		}
		if got, r := v.HostIO(fs.HostWrite, name, uint64(at), b, testTime+uint64(i+1000)); r != fs.OK || got != n {
			t.Fatal("write", i, at, got, r)
		}
		if i%53 != 0 && i != 1499 {
			continue
		}
		*cold = Volume{}
		if r := cold.Mount(img, v.Part(), false); r != fs.OK || cold.ReadOnly() || cold.ap.xid != v.ap.xid {
			t.Fatal("invalid tree", i, r)
		}
		a, z := &v.ap.edit, &cold.ap.edit
		if a.nref != z.nref || a.dataBlocks != z.dataBlocks || a.files.n != z.files.n || a.reserve != z.reserve {
			t.Fatal("cached metadata differs from cold mount", i)
		}
		for j := 0; j < a.nref; j++ {
			if a.refs[j] != z.refs[j] {
				t.Fatal("physical record", i, j)
			}
		}
		for j := 0; j < a.files.n; j++ {
			ka, va := a.files.item(j)
			kz, vz := z.files.item(j)
			if !bytes.Equal(ka, kz) || !bytes.Equal(va, vz) {
				t.Fatal("logical record", i, j)
			}
		}
		b = make([]byte, 64<<10)
		for off := 0; off < len(model); off += len(b) {
			if got, r := cold.HostIO(fs.HostRead, name, uint64(off), b, 0); r != fs.OK || got != len(b) || !bytes.Equal(b, model[off:off+len(b)]) {
				t.Fatal("read", i, off, got, r)
			}
		}
	}
	if out := os.Getenv("MEDIA_APFS_OUT"); out != "" {
		if err := os.WriteFile(filepath.Join(out, "APFS-fragmented.out"), img.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAPFSCacheExpiry(t *testing.T) {
	v, d, name, _ := fragmentedAPFS(t)
	e := &v.ap.edit
	at := e.metadata[e.catalog.n+2]
	p := v.cached(at * pageSize)
	if !p.verified || u32(p.data[28:]) != apRefs {
		t.Fatal("expected a validated physical-reference leaf")
	}
	v.evict(p)
	d.data[at*pageSize+173] ^= 1
	before := d.writes
	if _, r := v.HostIO(fs.HostWrite, name, 5, []byte("reject"), testTime); r != fs.BadData || d.writes != before || !v.ReadOnly() {
		t.Fatal("stale catalog survived leaf eviction", r, d.writes-before)
	}
}

func TestAPFSCheckedReservations(t *testing.T) {
	v := new(Volume)
	v.ap.blocks = 65536
	e := &v.ap.edit
	// Many tiny physically adjacent extents may belong to different files.
	// Fold only the reservations and preserve the individual owners.
	e.nref = len(e.refs)
	e.dataBlocks = uint64(e.nref)
	for i := range e.refs {
		e.refs[i] = apRef{uint64(i + 64 + i/512), 1, uint64(20 + i%7)}
	}
	before := e.refs
	if v.apCheckRefs(true) != fs.OK || v.zones.n != 4 || e.refs != before {
		t.Fatal("coalescing changed the references", v.zones.n)
	}
	for i, z := range v.zones.spans[:v.zones.n] {
		start := uint64(64 + i*513)
		if z != (zone{start, start + 512}) {
			t.Fatal(i, z)
		}
	}
	for _, at := range []uint64{64, 66, 512, 577, e.refs[e.nref-1].at} {
		v.zones.n = 0
		if v.zones.add(at, 1) != fs.OK || v.apCheckRefs(true) != fs.Corrupt {
			t.Fatal("missed metadata collision", at)
		}
	}
	for _, ref := range []apRef{{0, 1, 42}, {65, 1, 42}, {66, 0, 42}, {66, 2, 42}, {65535, 2, 42}, {66, ^uint64(0), 42}} {
		e.refs[2] = ref
		if v.apCheckRefs(false) != fs.Corrupt {
			t.Fatal("accepted invalid reference", ref)
		}
	}
	e.refs = before
	e.dataBlocks++
	if v.apCheckRefs(false) != fs.Corrupt {
		t.Fatal("wrong total")
	}
}

func TestAPFSBitmapRanges(t *testing.T) {
	var b, expect [41]byte
	for start := uint64(0); start < 8*uint64(len(b)); start++ {
		for count := uint64(1); count <= 8*uint64(len(b))-start; count++ {
			clear(b[:])
			clear(expect[:])
			for i := start; i < start+count; i++ {
				expect[i/8] |= 1 << (i % 8)
			}
			if !apMarkRange(b[:], start, count) || b != expect {
				t.Fatal(start, count)
			}
			apClearRange(b[:], start, count)
			if !zeroBytes(b[:]) {
				t.Fatal("leftover bits", start, count)
			}
			i := start + count - 1
			b[i/8] |= 1 << (i % 8)
			if apMarkRange(b[:], start, count) {
				t.Fatal("missed overlap", start, count)
			}
		}
	}
}
