package media

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

type transfer struct {
	op byte
	at uint64
	n  int
}

type requestLog struct {
	*image
	ops []transfer
}

func (d *requestLog) Read(at uint64, b []byte) bool {
	d.ops = append(d.ops, transfer{'r', at, len(b)})
	return d.image.Read(at, b)
}

func (d *requestLog) Write(at uint64, b []byte) bool {
	d.ops = append(d.ops, transfer{'w', at, len(b)})
	return d.image.Write(at, b)
}

func (d *requestLog) Flush() bool {
	d.ops = append(d.ops, transfer{'f', 0, 0})
	return d.image.Flush()
}

// Leave guard sectors on both sides and a short last page. Use the
// APFS commit path so only the staged sectors and barriers are issued.
func testCache() (*Volume, *requestLog) {
	const size = 40*pageSize + 3*sector
	d := &requestLog{image: &image{data: bytes.Repeat([]byte{0xa5}, size+4*sector)}}
	return &Volume{disk: d, part: block.Part{First: 2, Sectors: size / sector, System: "APFS"}, bytes: size}, d
}

func TestCacheTransfers(t *testing.T) {
	v, d := testCache()
	data := bytes.Repeat([]byte{0x31}, 2*block.MaxTransfer)
	v.stage(0, data, payload)
	got := make([]byte, len(data))
	if !v.read(0, got) || !bytes.Equal(got, data) || len(d.ops) != 0 {
		t.Fatal("aligned overwrite performed I/O or an in-flight read lost staged bytes", d.ops)
	}
	if r := v.finish(fs.OK); r != fs.OK {
		t.Fatal(r)
	}
	want := []transfer{{'w', 2, block.MaxTransfer}, {'w', 2 + block.MaxTransfer/sector, block.MaxTransfer}, {'f', 0, 0}}
	if !reflect.DeepEqual(d.ops, want) {
		t.Fatalf("sequential write %v want %v", d.ops, want)
	}
	d.ops = nil
	clear(got)
	if !v.read(0, got[:1]) || got[0] != data[0] || len(d.ops) != 0 {
		t.Fatal("lost committed cache page")
	}
	v.invalidate()
	if !v.read(0, got) || !bytes.Equal(got, data) || !reflect.DeepEqual(d.ops, []transfer{{'r', 2, block.MaxTransfer}, {'r', 2 + block.MaxTransfer/sector, block.MaxTransfer}}) {
		t.Fatal("incorrect large read", d.ops)
	}
	d.ops = nil
	at := v.bytes - 1
	v.stage(at, []byte{0x11}, payload)
	if r := v.finish(fs.OK); r != fs.OK {
		t.Fatal(r)
	}
	want = []transfer{{'r', 2 + 40*pageSize/sector, 3 * sector}, {'w', 2 + 40*pageSize/sector + 2, sector}, {'f', 0, 0}}
	if !reflect.DeepEqual(d.ops, want) {
		t.Fatal("short last page", d.ops)
	}
	expected := bytes.Repeat([]byte{0xa5}, len(d.data))
	copy(expected[2*sector:], data)
	expected[2*sector+at] = 0x11
	if !bytes.Equal(d.data, expected) {
		t.Fatal("changed a guard byte")
	}
}

func TestCommitOrderAndCacheWrap(t *testing.T) {
	v, d := testCache()
	// The first run wraps through cache slot zero. Its sectors must be
	// issued only once. A single later-phase sector splits the next run.
	v.hand = len(v.pages) - 2
	data := bytes.Repeat([]byte{0x38}, 7*pageSize)
	v.stage(0, data, payload)
	v.stage(4*pageSize+sector, []byte{1}, release)
	v.stage(4*pageSize+sector+10, []byte{2}, record)
	v.stage(3*pageSize, bytes.Repeat([]byte{3}, pageSize), allocation)
	if r := v.finish(fs.OK); r != fs.OK {
		t.Fatal(r)
	}
	var seen [7 * pageSize / sector]int
	phase := 1
	for _, req := range d.ops {
		if req.op == 'f' {
			phase++
			continue
		}
		if req.op != 'w' || req.n <= 0 || req.n > block.MaxTransfer || req.n%sector != 0 {
			t.Fatal("bad transfer", req)
		}
		for i := int(req.at) - 2; i < int(req.at)-2+req.n/sector; i++ {
			if i < 0 || i >= len(seen) || seen[i] != 0 {
				t.Fatalf("duplicate or out-of-range sector %d in %v", i, d.ops)
			}
			seen[i] = phase
		}
	}
	if phase != 4 {
		t.Fatalf("wrong number of barriers %v", d.ops)
	}
	for i, got := range seen {
		want := 1
		if i*sector/pageSize == 3 {
			want = 2
		}
		if i == 4*pageSize/sector+1 {
			want = 3
		}
		if got != want {
			t.Fatalf("sector %d reached phase %d want %d in %v", i, got, want, d.ops)
		}
	}
	b := d.data[2*sector+4*pageSize+sector:]
	if b[0] != 1 || b[10] != 2 || b[1] != 0x38 {
		t.Fatal("lost sector updates")
	}
}

func TestCacheRejectsFailedPlan(t *testing.T) {
	v, d := testCache()
	v.stage(0, make([]byte, pageSize), payload)
	v.stage(^uint64(0)-2, []byte{1, 2, 3, 4}, payload)
	v.stage(0, []byte{2}, release)
	if r := v.finish(fs.NoSpace); r != fs.Corrupt || len(d.ops) != 0 || !v.Damaged() || !v.ReadOnly() || v.changed {
		t.Fatal(r, d.ops)
	}
	var b [1]byte
	if !v.read(0, b[:]) || b[0] != 0xa5 {
		t.Fatal("unpublished data visible after abort")
	}

	v, d = testCache()
	d.failFlush = 1
	v.stage(0, make([]byte, pageSize), payload)
	v.stage(pageSize, make([]byte, pageSize), directory)
	if r := v.finish(fs.OK); r != fs.IOError || !v.Damaged() || !v.ReadOnly() || d.writes != 1 || d.flushes != 1 {
		t.Fatal(r, d.ops)
	}
	if !v.read(pageSize, b[:]) || b[0] != 0xa5 {
		t.Fatal("metadata published after data barrier failed")
	}
}

func TestCacheMissingSectors(t *testing.T) {
	v, d := testCache()
	fill := bytes.Repeat([]byte{0x34}, sector)
	v.stage(sector, fill, payload)
	v.stage(6*sector, fill, payload)
	if len(d.ops) != 0 {
		t.Fatal("read on aligned overwrite", d.ops)
	}
	b := make([]byte, pageSize)
	if !v.read(0, b) {
		t.Fatal(v.err)
	}
	want := []transfer{{'r', 2, sector}, {'r', 4, 4 * sector}, {'r', 9, sector}}
	if !reflect.DeepEqual(d.ops, want) {
		t.Fatal("missing-sector reads", d.ops)
	}
	for i, ch := range b {
		expect := byte(0xa5)
		if i/sector == 1 || i/sector == 6 {
			expect = 0x34
		}
		if ch != expect {
			t.Fatalf("sector %d byte %d got %02x", i/sector, i, ch)
		}
	}
	d.ops = nil
	v.stage(sector+4, []byte("test"), record)
	if r := v.finish(fs.OK); r != fs.OK {
		t.Fatal(r)
	}
	want = []transfer{{'w', 8, sector}, {'f', 0, 0}, {'w', 3, sector}, {'f', 0, 0}}
	if !reflect.DeepEqual(d.ops, want) {
		t.Fatal("wrong dirty sectors", d.ops)
	}
	d.ops = nil
	v.stage(v.bytes-2*sector, fill, payload)
	if !v.read(v.bytes-3*sector, b[:3*sector]) || !bytes.Equal(b[sector:2*sector], fill) || b[0] != 0xa5 || b[3*sector-1] != 0xa5 {
		t.Fatal("short last page")
	}
	if r := v.finish(fs.NoSpace); r != fs.NoSpace || v.changed || len(d.ops) != 2 || d.writes != 2 {
		t.Fatal("failed plan wrote data", r, d.ops)
	}
	if !v.read(v.bytes-2*sector, b[:sector]) || b[0] != 0xa5 {
		t.Fatal("stale sector after failed plan")
	}
}

func TestCacheMergePartialEnds(t *testing.T) {
	for _, n := range []int{pageSize, block.MaxTransfer, block.MaxTransfer + sector} {
		v, d := testCache()
		data := bytes.Repeat([]byte{0x3b}, n)
		v.stage(3*sector, data, payload)
		v.stage(3*sector+uint64(n), bytes.Repeat([]byte{1}, sector), directory)
		if r := v.finish(fs.OK); r != fs.OK {
			t.Fatal(r)
		}
		want := []transfer{{'w', 5, min(n, block.MaxTransfer)}}
		if n > block.MaxTransfer {
			want = append(want, transfer{'w', 5 + block.MaxTransfer/sector, n - block.MaxTransfer})
		}
		want = append(want, transfer{'f', 0, 0}, transfer{'w', 5 + uint64(n/sector), sector}, transfer{'f', 0, 0})
		if !reflect.DeepEqual(d.ops, want) || !bytes.Equal(data, d.data[5*sector:5*sector+n]) || d.data[5*sector-1] != 0xa5 || d.data[6*sector+n] != 0xa5 {
			t.Fatalf("transfer length %d, got %v want %v", n, d.ops, want)
		}
	}
}

func TestCacheCollisionAndPinning(t *testing.T) {
	const stride = 513 * pageSize
	d := &sparseDisk{size: 512 * stride, pages: map[uint64][]byte{}}
	v := &Volume{disk: d, part: block.Part{Sectors: d.Sectors(), System: "APFS"}, bytes: d.size}
	// These addresses share a single hash chain. Repeatedly evict from
	// its middle and tail while one member has unpublished contents.
	v.stage(stride, []byte("draft"), record)
	var b [5]byte
	for i := 2; i < 510; i++ {
		at := uint64(i) * stride
		if v.bucket(at) != v.bucket(stride) {
			t.Fatal("not a collision")
		}
		if !v.read(at, b[:]) || !zeroBytes(b[:]) || !v.read(stride, b[:]) || string(b[:]) != "draft" {
			t.Fatal("aliased or lost page", i, v.err)
		}
	}
	for i := range len(v.pages) {
		v.stage(uint64(i+1)*stride, []byte{byte(i + 1)}, record)
	}
	v.stage(0, []byte{1}, payload)
	if r := v.finish(fs.OK); r != fs.TooLarge || len(d.pages) != 0 {
		t.Fatal("full cache committed", r, len(d.pages))
	}
	for _, head := range v.buckets {
		if head != 0 {
			t.Fatal("surviving hash chain after invalidation")
		}
	}
}

func TestExt4ValidationExpiry(t *testing.T) {
	for _, which := range []string{"data bitmap", "inode bitmap", "directory", "different owner", "different seed"} {
		t.Run(which, func(t *testing.T) {
			d := fixture(t, "ext4")
			v := mount(t, d, "ext4")
			var at uint64
			var check func() fs.Result
			switch which {
			case "data bitmap", "inode bitmap":
				inode := which == "inode bitmap"
				var m extMap
				check = func() fs.Result { return v.extBitmap(&m, 0, inode) }
				if r := check(); r != fs.OK {
					t.Fatal(r)
				}
				at = m.desc.block(0) * v.ext.unit
				if inode {
					at = m.desc.block(4) * v.ext.unit
				}
			default:
				var e extInode
				if r := v.extGet(extRoot, &e, false); r != fs.OK {
					t.Fatal(r)
				}
				var buf [pageSize]byte
				check = func() fs.Result {
					var r fs.Result
					at, _, r = v.extDirBlock(&e, 0, buf[:v.ext.unit])
					return r
				}
				if r := check(); r != fs.OK {
					t.Fatal(r)
				}
				if which == "different owner" {
					e.id++
				}
				if which == "different seed" {
					e.seed++
				}
			}
			if which != "different owner" && which != "different seed" {
				if r := check(); r != fs.OK {
					t.Fatal("cached check", r)
				}
				v.stage(at+17, []byte{d.data[at+17] ^ 1}, allocation)
			}
			if r := check(); r != fs.BadData && r != fs.Corrupt {
				t.Fatal("accepted stale validation", r)
			}
			if r := v.finish(fs.BadData); r != fs.BadData || d.writes != 0 || !v.ReadOnly() {
				t.Fatal("published invalid data", r)
			}
		})
	}
}

// A cache reset must drop the contiguous-stream validation along with
// the allocation bitmap, even when the next write is to another cluster.
func TestExFATValidationExpiry(t *testing.T) {
	d := fixture(t, "exFAT")
	v := mount(t, d, "exFAT")
	path := []byte("file")
	if _, r := v.HostIO(fs.HostPut, path, 0, make([]byte, 3*v.ex.unit), testTime); r != fs.OK {
		t.Fatal(r)
	}
	f, r := v.lookup(path)
	if r != fs.OK || !f.ex.flat || f.stream() != v.ex.checked {
		t.Fatal("missing cached stream", r)
	}
	// Mark the second cluster free while the first stays allocated.
	bit := f.id - 2 + 1
	d.data[v.ex.bitmap+bit/8] &^= 1 << (bit % 8)
	v.invalidate()
	before := d.writes
	if _, r := v.HostIO(fs.HostWrite, path, 0, []byte("change"), testTime); r != fs.Corrupt || d.writes != before || !v.ReadOnly() {
		t.Fatalf("stale allocation check: %v, %d writes", r, d.writes-before)
	}
}
