package fs

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

type measuredDisk struct {
	*memoryDisk
	read, written, flushes int
}

func (d *measuredDisk) Read(lba uint64, b []byte) bool {
	d.read += len(b)
	return d.memoryDisk.Read(lba, b)
}

func (d *measuredDisk) Write(lba uint64, b []byte) bool {
	d.written += len(b)
	return d.memoryDisk.Write(lba, b)
}

func (d *measuredDisk) Flush() bool {
	d.flushes++
	return d.memoryDisk.Flush()
}

// Measure work at the device boundary instead of asserting a timing
// threshold. A whole-file rewrite would move over a GiB in each direction.
func TestPositionedTraffic(t *testing.T) {
	v, base := large(t, 12)
	d := &measuredDisk{memoryDisk: base}
	want(t, mount(v, d), OK)
	empty := v.FreeBytes()
	name := []byte("work")
	data, patch := noise(4<<20, 19), noise(BlockSize, 87)
	want(t, v.Write(name, data, false), OK)
	want(t, v.Write([]byte("other"), patch, false), OK)
	free := v.FreeBytes()
	d.read, d.written, d.flushes = 0, 0, 0
	for i := range 256 {
		j := (i*151 + 17) % 256
		at := (4*j + j%4) * BlockSize
		put32(patch, uint32(i))
		n, r := v.HostIO(HostWrite, name, uint64(at), patch, uint64(42+i))
		want(t, r, OK)
		if n != len(patch) {
			t.Fatal("short write", i, n)
		}
		copy(data[at:], patch)
	}
	t.Logf("256 separate 4 KiB writes: %d bytes read, %d bytes written, %d flushes", d.read, d.written, d.flushes)
	if d.read > 1<<20 || d.written > 4<<20 || d.flushes != 2*256 {
		t.Fatal("unexpected I/O amplification or missing durability barrier")
	}
	for i := 0; i < 2; i++ {
		if v.Damaged() || v.ReadOnly() || v.FreeBytes() != free {
			t.Fatalf("pass %d: damaged or leaked blocks, %d free, want %d", i, v.FreeBytes(), free)
		}
		content(t, v, "work", data)
		content(t, v, "other", noise(BlockSize, 87))
		e, r := v.Stat(name)
		want(t, r, OK)
		buf := make([]byte, BlockSize+57)
		for k := range 1024 {
			at := (k*563+1023)%1024*BlockSize + 23
			n, r := v.ReadBytes(e.Number, uint64(at), buf)
			want(t, r, OK)
			if n != min(len(buf), len(data)-at) || !bytes.Equal(buf[:n], data[at:at+n]) {
				t.Fatal("bad seek after replacement", at)
			}
		}
		if i == 0 {
			want(t, mount(v, d), OK)
		}
	}
	want(t, v.Remove(name), OK)
	want(t, v.Remove([]byte("other")), OK)
	if v.FreeBytes() != empty {
		t.Fatal("block leak")
	}
	for i := range v.slots() {
		if v.node(i)[0] != freeNode {
			t.Fatal("leaked table slot", i)
		}
	}
}

// Alternating reads on two fragmented files invalidate cached seek points.
// Mix small in-place edits with multi-buffer ranges, extensions, simultaneous
// truncations, and a source borrowed from the volume's own read buffer.
func TestPositionedModel(t *testing.T) {
	v, d := large(t, 12)
	v.UnixNames = true
	r := rand.New(rand.NewPCG(43, 67))
	names := [2]string{"long name with spaces 1", "隣"}
	var nums [2]int
	var model [2][]byte
	source := noise(MaxSize, 777)
	want(t, v.Write([]byte("src"), source, false), OK)
	for i, name := range names {
		model[i] = noise((2<<20)+i+1, uint64(i*57))
		want(t, v.Write([]byte(name), model[i], false), OK)
		e, err := v.Stat([]byte(name))
		want(t, err, OK)
		nums[i] = e.Number
		want(t, v.SetMetadata(e.Number, 0613, 21, 22, 23), OK)
	}
	var pinned File
	want(t, v.Pin([]byte(names[0]), &pinned), OK)
	want(t, v.Rewrite(nums[0], 5, source, uint64(len(model[0])), 25), Busy)
	want(t, v.Rewrite(nums[0], 0, nil, 0, 25), Busy)
	v.Unpin(&pinned)
	check := func(step int) {
		t.Helper()
		if v.ReadOnly() || v.Damaged() {
			t.Fatal("bad mount", step)
		}
		for i, name := range names {
			content(t, v, name, model[i])
		}
		content(t, v, "src", source)
	}
	buf := make([]byte, 2*BlockSize+7)
	for step := range 1200 {
		i := step % 2
		ref := model[i]
		at, n := r.IntN(len(ref)+1), 1+r.IntN(2*BlockSize)
		if step < 600 {
			at, n = r.IntN(512)*BlockSize, r.IntN(511)+1
		}
		size := max(len(ref), at+n)
		if step >= 600 {
			switch step % 23 {
			case 0:
				at, n, size = 0, 0, r.IntN(2<<20)
			case 1:
				at, n = len(ref)+r.IntN(MaxSize+1), r.IntN(1025)
				size = at + n + r.IntN(1000)
			case 2:
				n = 2*MaxSize + 513
				size = max(len(ref), at+n)
			case 3:
				size = at + n
			case 4:
				at, n, size = 0, 0, len(ref)
			case 5:
				at, n = len(ref), MaxSize
				size = at + n
			case 6:
				at, n, size = 0, 0, (len(ref)/2/BlockSize)*BlockSize
			case 7:
				n = MaxSize
				size = at + n + r.IntN(MaxSize)
			}
		}
		var patch []byte
		if n == MaxSize {
			var err Result
			patch, err = v.Read([]byte("src"))
			want(t, err, OK)
		} else {
			patch = noise(n, uint64(step+190))
		}
		modified := uint64(step + 50)
		if err := v.Rewrite(nums[i], uint64(at), patch, uint64(size), modified); err != OK {
			t.Fatalf("step %d: %d+%d -> %d from %d: %v", step, at, n, size, len(ref), err)
		}
		if size > len(ref) {
			ref = append(ref, make([]byte, size-len(ref))...)
		}
		ref = ref[:size]
		if n == MaxSize {
			patch = source
		}
		copy(ref[at:], patch)
		model[i] = ref
		if step%79 == 0 {
			want(t, mount(v, d), OK)
			check(step)
		}
		mode, mtime := v.Attributes(nums[i])
		a, m, c := v.Times(nums[i])
		if mode != 0613 || a != 21 || m != modified || mtime != modified || c != modified {
			t.Fatal("changed attributes", step, mode, a, m, c)
		}
		for j := range model {
			at := r.IntN(len(model[j]) + 1)
			n, err := v.ReadBytes(nums[j], uint64(at), buf)
			want(t, err, OK)
			if n != min(len(model[j])-at, len(buf)) || !bytes.Equal(buf[:n], model[j][at:at+n]) {
				t.Fatal("stale extent", step, j, at)
			}
		}
	}
	want(t, mount(v, d), OK)
	check(1200)
}

// Keep the original version when the edit runs out of blocks partway
// through. A retry touching only one page needs exactly one free block.
func TestPositionedFullDisk(t *testing.T) {
	v, d := small(t)
	data := noise(int(v.FreeBytes())-BlockSize, 72)
	name := []byte("full")
	want(t, v.Write(name, data, false), OK)
	e, err := v.Stat(name)
	want(t, err, OK)
	patch := noise(BlockSize, 42)
	size := uint64(len(data))
	want(t, v.Rewrite(e.Number, 1, patch, size, 1), NoSpace)
	if v.FreeBytes() != BlockSize || v.ReadOnly() {
		t.Fatal("space not reclaimed")
	}
	content(t, v, "full", data)
	want(t, v.Rewrite(e.Number, BlockSize, patch, size, 2), OK)
	copy(data[BlockSize:], patch)
	want(t, mount(v, d), OK)
	if v.FreeBytes() != BlockSize || v.ReadOnly() {
		t.Fatal("lost blocks on mount")
	}
	content(t, v, "full", data)
}

func TestPositionedFullTable(t *testing.T) {
	v, d := small(t)
	name := []byte("edit")
	data := noise(3*inline*BlockSize, 17)
	want(t, v.Write(name, data, false), OK)
	e, err := v.Stat(name)
	want(t, err, OK)
	for i := range inline/2 - 1 {
		at := (3*i + 1) * BlockSize
		data[at]++
		want(t, v.Rewrite(e.Number, uint64(at), data[at:at+1], uint64(len(data)), 1), OK)
	}
	for i := 1; i < MaxFiles; i++ {
		want(t, v.Touch([]byte(fmt.Sprintf("file%d", i))), OK)
	}
	if v.freeSlot() != -1 {
		t.Fatal("table should be full")
	}
	free := v.FreeBytes()
	// Splitting another extent needs a continuation slot. A complete
	// compact copy can still fit without one.
	at := len(data) - 2*BlockSize
	data[at]++
	want(t, v.Rewrite(e.Number, uint64(at), data[at:at+1], uint64(len(data)), 2), OK)
	want(t, mount(v, d), OK)
	if v.freeSlot() != -1 || v.FreeBytes() != free || v.ReadOnly() {
		t.Fatal("bad compaction")
	}
	content(t, v, "edit", data)
}

// Interrupt any individual sector of a multi-sector request, or any
// flush. A failure can occur even after the whole sector reached media.
// Count subsequent writes instead of assuming the device stays offline.
type interruptedDisk struct {
	*memoryDisk
	cut, step, prefix int
	after             int
	isolated          bool // earlier sectors of this request were lost too
}

func (d *interruptedDisk) interrupted() bool {
	d.step++
	if d.step > d.cut {
		d.after++
	}
	return d.step == d.cut
}

func (d *interruptedDisk) Write(lba uint64, b []byte) bool {
	for offset := 0; offset < len(b); offset += block.SectorSize {
		if d.interrupted() {
			first := 0
			if d.isolated {
				first = offset
			}
			copy(d.b[int(lba)*block.SectorSize+first:], b[first:offset+d.prefix])
			return false
		}
	}
	return d.memoryDisk.Write(lba, b)
}

func (d *interruptedDisk) Flush() bool {
	return !d.interrupted() && d.memoryDisk.Flush()
}

func TestPositionedSectorRecovery(t *testing.T) {
	v, base := small(t)
	v.UnixNames = true
	name := []byte("patched")
	before, other := noise(147*BlockSize, 73), noise(147*BlockSize, 24)
	for i := 0; i < len(before); i += BlockSize {
		want(t, v.Write(name, before[i:i+BlockSize], true), OK)
		want(t, v.Write([]byte("next"), other[i:i+BlockSize], true), OK)
	}
	e, err := v.Stat(name)
	want(t, err, OK)
	want(t, v.SetMetadata(e.Number, 0600, 2, 3, 4), OK)
	free := v.FreeBytes()
	pristine := bytes.Clone(base.b)
	for _, edit := range []struct{ at, length int }{
		{78*BlockSize - 37, BlockSize + 77}, // replace the complete chain
		{2*BlockSize + 23, 1},               // share all continuation records
		{60*BlockSize + 35, 147},            // share the tail after two new records
	} {
		start := edit.at
		patch := noise(edit.length, 9)
		after := bytes.Clone(before)
		copy(after[start:], patch)
		for _, prefix := range []int{0, 4, 257, block.SectorSize - 1, block.SectorSize} {
			for cut := 1; ; cut++ {
				copy(base.b, pristine)
				d := &interruptedDisk{memoryDisk: base, cut: cut, prefix: prefix}
				want(t, mount(v, d), OK)
				err := v.Rewrite(e.Number, uint64(start), patch, e.Size, 10)
				shared := v.draft.blocks < node(v.draft.old[:]).blocks()
				if err != OK && (err != IOError || !v.ReadOnly()) || d.after != 0 {
					t.Fatalf("cut %d prefix %d: result %v, %d further writes", cut, prefix, err, d.after)
				}
				want(t, mount(v, base), OK)
				got, r := read(v, string(name))
				want(t, r, OK)
				a, m, c := v.Times(e.Number)
				old := bytes.Equal(got, before) && m == 3 && c == 4
				newVersion := bytes.Equal(got, after) && m == 10 && c == 10
				if v.ReadOnly() || v.Damaged() || v.FreeBytes() != free || a != 2 || !(newVersion || old && err != OK) {
					t.Fatalf("cut %d prefix %d: inconsistent version, %v, times %d %d %d", cut, prefix, err, a, m, c)
				}
				want(t, v.Verify(name), OK)
				content(t, v, "next", other)
				want(t, v.Rewrite(e.Number, uint64(start), patch, e.Size, 11), OK)
				content(t, v, string(name), after)
				if err == OK {
					if shared != (edit.length < BlockSize) {
						t.Fatal("unexpected tail sharing", edit, shared)
					}
					break
				}
			}
		}
	}
}

// Fill the home blocks before attaching the store, so a one-page
// replacement must claim a new chunk. Even if the device reports the
// final flush as failed, it can have published the file's new root.
func TestPositionedAmbiguousPublish(t *testing.T) {
	v, base := large(t, 4)
	want(t, v.Mount(base, make([]byte, Memory)), OK)
	before := noise(int(v.FreeBytes()), 89)
	name := []byte("full-home")
	want(t, v.Write(name, before, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	pristine := bytes.Clone(base.b)
	patch := noise(BlockSize, 28)
	after := bytes.Clone(before)
	copy(after[BlockSize:], patch)
	d := &interruptedDisk{memoryDisk: base, cut: 1 << 30}
	want(t, mount(v, d), OK)
	free := v.FreeBytes()
	want(t, v.Rewrite(e.Number, BlockSize, patch, e.Size, 31), OK)
	end := d.step
	for _, cut := range []int{end - 1, end} {
		copy(base.b, pristine)
		d.cut, d.step, d.prefix, d.after = cut, 0, block.SectorSize, 0
		want(t, mount(v, d), OK)
		want(t, v.Rewrite(e.Number, BlockSize, patch, e.Size, 31), IOError)
		if !v.ReadOnly() || d.after != 0 {
			t.Fatal("I/O continued after failed publish", d.after)
		}
		want(t, mount(v, base), OK)
		if v.ReadOnly() || v.Damaged() || v.FreeBytes() != free {
			t.Fatal("damaged after publish", cut)
		}
		content(t, v, string(name), after)
	}
}

// Force fresh continuation slots to wrap between the last sector and
// holes near the front. Both records of one sector may be allocated.
func TestPositionedTableWrap(t *testing.T) {
	v, d := small(t)
	name := []byte("chain")
	before, other := noise(147*BlockSize, 33), noise(147*BlockSize, 81)
	for i := 0; i < len(before); i += BlockSize {
		want(t, v.Write(name, before[i:i+BlockSize], true), OK)
		want(t, v.Write([]byte("other"), other[i:i+BlockSize], true), OK)
	}
	e, r := v.Stat(name)
	want(t, r, OK)
	for i := v.freeSlot(); i < MaxFiles; i++ {
		want(t, v.Touch([]byte(fmt.Sprintf("slot%d", i))), OK)
	}
	for _, slot := range []int{17, 24, 25, 3500, MaxFiles - 1} {
		want(t, v.Remove([]byte(fmt.Sprintf("slot%d", slot))), OK)
	}
	free := v.FreeBytes()
	v.nextSlot = 254
	start := 46 * BlockSize
	patch := noise(3*BlockSize, 72)
	want(t, v.Rewrite(e.Number, uint64(start), patch, e.Size, 5), OK)
	copy(before[start:], patch)
	want(t, mount(v, d), OK)
	next := v.node(e.Number - 1).next()
	for _, slot := range []int{3500, MaxFiles - 1, 17, 24, 25} {
		if next != slot {
			t.Fatalf("expected slot %d, got %d", slot, next)
		}
		next = v.node(next).next()
	}
	if v.Damaged() || v.ReadOnly() || v.FreeBytes() != free {
		t.Fatal("failed to recover the wrapped table")
	}
	content(t, v, string(name), before)
	content(t, v, "other", other)
}

// A fragmented file can outgrow the bounded seek index and need several
// maximum-sized table transfers. Reads must still find the correct page.
func TestPositionedLongChain(t *testing.T) {
	if testing.Short() {
		t.Skip("large fragmented file")
	}
	v, d := large(t, 39)
	empty := v.FreeBytes()
	name := []byte("long")
	data := make([]byte, 30<<20)
	want(t, v.Write(name, data, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	for i := 1; i < len(data)/BlockSize; i += 2 {
		at := i * BlockSize
		put32(data[at:], uint32(i))
		want(t, v.Rewrite(e.Number, uint64(at), data[at:at+4], e.Size, uint64(i)), OK)
	}
	want(t, mount(v, d), OK)
	if v.ReadOnly() || v.Damaged() {
		t.Fatal("bad remount")
	}
	var buf [4]byte
	for i := range 250 {
		block := len(data)/BlockSize - 1 - (i*163)%7400
		n, r := v.ReadBytes(e.Number, uint64(block)*BlockSize, buf[:])
		want(t, r, OK)
		if n != 4 || !bytes.Equal(buf[:], data[block*BlockSize:][:4]) {
			t.Fatal("wrong block", block)
		}
	}
	if v.seek.n != len(v.seek.points) {
		t.Fatal("did not exhaust index", v.seek.n)
	}
	content(t, v, string(name), data)
	want(t, v.Remove(name), OK)
	if v.FreeBytes() != empty {
		t.Fatal("leaked blocks")
	}
	for i := range v.slots() {
		if v.node(i)[0] != freeNode {
			t.Fatal("leaked record", i)
		}
	}
}

// Clean bytes from a locked mount can replace the read for the CRC delta.
// Only exact matches can skip the data phase. A hit must still publish
// metadata and a miss must still perform both durability barriers.
func TestCachedRewrite(t *testing.T) {
	v, base := large(t, 8)
	v.UnixNames = true
	d := &measuredDisk{memoryDisk: base}
	want(t, mount(v, d), OK)
	name := []byte("cache")
	data := noise(4*MaxSize, 101)
	want(t, v.Write(name, data, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	want(t, v.SetMetadata(e.Number, 0640, 41, 42, 43), OK)
	free := v.FreeBytes()
	for i, tc := range []struct {
		at, length int
		hit, same  bool
	}{
		{MaxSize, MaxSize, true, true},
		{MaxSize, MaxSize, true, false},
		{2 * MaxSize, BlockSize, false, false},
		{2*MaxSize + 1, BlockSize, true, false},       // unaligned
		{BlockSize, MaxSize + BlockSize, true, false}, // two staging buffers
	} {
		part := data[tc.at : tc.at+tc.length]
		var old []byte
		if tc.hit {
			old = part
		}
		patch := bytes.Clone(part)
		if !tc.same {
			patch[len(patch)-1] ^= 1
		}
		now := 100 + uint64(i)
		d.read, d.written, d.flushes = 0, 0, 0
		want(t, v.RewriteCached(e.Number, uint64(tc.at), patch, e.Size, now, old), OK)
		if tc.same {
			if d.written != block.SectorSize || d.flushes != 1 {
				t.Fatal("identical data write", d.written, d.flushes)
			}
		} else if d.written < tc.length+block.SectorSize || d.flushes != 2 {
			t.Fatal("missing data or flush", i, d.written, d.flushes)
		}
		eligible := tc.hit && tc.at%BlockSize == 0
		if (d.read == 0) != eligible {
			t.Fatal("unexpected old data read", i, d.read)
		}
		copy(part, patch)
		want(t, mount(v, d), OK)
		content(t, v, string(name), data)
		mode, _ := v.Attributes(e.Number)
		a, m, c := v.Times(e.Number)
		if v.Damaged() || v.FreeBytes() != free || mode != 0640 || a != 41 || m != now || c != now {
			t.Fatal("bad remount", i, mode, a, m, c)
		}
	}
}

// A full sequential pass after random writes should recover long runs
// without reserving space beyond the requested blocks.
func TestRewriteAfterRandomWrites(t *testing.T) {
	v, d := large(t, 32)
	v.UnixNames = true
	want(t, mount(v, d), OK)
	var ids [2]int
	var data [2][]byte
	for i, name := range []string{"one", "two"} {
		data[i] = noise(8<<20, uint64(i+1))
		want(t, v.Write([]byte(name), data[i], false), OK)
		e, r := v.Stat([]byte(name))
		want(t, r, OK)
		ids[i] = e.Number
	}
	free := v.FreeBytes()
	patch := noise(16<<10, 31)
	perFile := len(data[0]) / len(patch)
	write := func(j, value int) {
		t.Helper()
		i, at := j/perFile, j%perFile*len(patch)
		put32(patch, uint32(value))
		want(t, v.Rewrite(ids[i], uint64(at), patch, uint64(len(data[i])), 21), OK)
		copy(data[i][at:], patch)
	}
	r := rand.New(rand.NewPCG(133, 631))
	for i := range 3 * perFile {
		write(r.IntN(2*perFile), i)
	}
	for i := range 2 * perFile {
		write(i, 3*perFile+i)
	}
	want(t, mount(v, d), OK)
	for i, name := range []string{"one", "two"} {
		content(t, v, name, data[i])
		n := v.node(ids[i] - 1)
		var c cursor
		for c.first < n.blocks() {
			v.advance(n, &c, int(u32(v.extent(n, &c)[4:])))
		}
		t.Logf("%s after one pass: %d extents", name, c.index)
		if c.index > 32 || v.FreeBytes() != free || v.Damaged() {
			t.Fatal("fragmented or leaking after sequential rewrite", name, c.index, v.FreeBytes(), free)
		}
	}
}

// Commit ordinary writes, a single batch, and a two-batch draft.
// Cut power at 64 KiB boundaries, both barriers and publication.
// A metadata-only rewrite can be interrupted at publication too.
func TestCachedRewriteRecovery(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) { cachedRewriteRecovery(t, false, 4) })
	t.Run("batch", func(t *testing.T) { cachedRewriteRecovery(t, true, 4) })
	t.Run("two-batches", func(t *testing.T) { cachedRewriteRecovery(t, true, 8) })
}

func cachedRewriteRecovery(t *testing.T, batch bool, parts int) {
	v, base := small(t)
	v.UnixNames = true
	name := []byte("write")
	before := noise((parts+2)*MaxSize, 17)
	want(t, v.Write(name, before, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	want(t, v.SetMetadata(e.Number, 0600, 2, 3, 4), OK)
	free, initial := v.FreeBytes(), bytes.Clone(base.b)
	const sectors = MaxSize / block.SectorSize
	old := before[MaxSize : (parts+1)*MaxSize]
	for _, same := range []bool{false, true} {
		next := bytes.Clone(before)
		patch := next[MaxSize : (parts+1)*MaxSize]
		var steps int
		if !same {
			copy(patch, noise(len(patch), 21))
			steps = parts*sectors + 1
		}
		steps += 2 // root sector and its flush
		for cut := 1; cut <= steps+1; cut++ {
			if !same && cut <= parts*sectors && cut%sectors > 1 {
				continue
			}
			for _, prefix := range []int{0, 257, block.SectorSize} {
				copy(base.b, initial)
				d := &interruptedDisk{memoryDisk: base, cut: cut, prefix: prefix}
				if batch {
					want(t, mount(v, &batchDisk{Device: d}), OK)
					v.BatchWrites = true
				} else {
					want(t, mount(v, d), OK)
				}
				r := v.RewriteCached(e.Number, MaxSize, patch, e.Size, 10, old)
				if cut <= steps {
					want(t, r, IOError)
					if !v.ReadOnly() || d.after != 0 {
						t.Fatal("continued on ambiguous write", cut, prefix)
					}
				} else {
					want(t, r, OK)
				}
				want(t, mount(v, base), OK)
				want(t, v.Verify(name), OK)
				got, r := read(v, string(name))
				want(t, r, OK)
				a, m, c := v.Times(e.Number)
				intact := bytes.Equal(got, before) && m == 3 && c == 4 && cut <= steps
				changed := bytes.Equal(got, next) && m == 10 && c == 10 && cut >= steps-1
				if v.Damaged() || v.ReadOnly() || a != 2 || v.FreeBytes() != free || !intact && !changed {
					t.Fatalf("partial rewrite after cut %d, prefix %d, identical %t", cut, prefix, same)
				}
			}
		}
	}
}

// If a composite write needs too much scratch space the caller may
// retry individual device transfers. The failed draft must leak nothing.
func TestCachedRewriteFullDisk(t *testing.T) {
	v, d := small(t)
	data := noise(int(v.FreeBytes())-MaxSize, 17)
	name := []byte("nearly-full")
	want(t, v.Write(name, data, false), OK)
	e, r := v.Stat(name)
	want(t, r, OK)
	patch := noise(4*MaxSize, 31)
	want(t, v.RewriteCached(e.Number, 0, patch, e.Size, 2, data[:len(patch)]), NoSpace)
	if v.FreeBytes() != MaxSize || v.ReadOnly() {
		t.Fatal("failed draft did not release its blocks")
	}
	content(t, v, string(name), data)
	for i := 0; i < len(patch); i += MaxSize {
		want(t, v.Rewrite(e.Number, uint64(i), patch[i:i+MaxSize], e.Size, 3), OK)
	}
	copy(data, patch)
	want(t, mount(v, d), OK)
	content(t, v, string(name), data)
	if v.FreeBytes() != MaxSize || v.Damaged() {
		t.Fatal("blocks lost on short retry")
	}
}
