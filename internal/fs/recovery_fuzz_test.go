package fs

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

// A fragmented file with a partial last sector exercises continuation
// boundaries, appends and truncations. Choose the power cut relative to
// the actual request count so even a long edit can lose its final flush.
func FuzzPositionedRecovery(f *testing.F) {
	const name = "work"
	const length = 66*BlockSize + 73
	before, neighbour := noise(length, 45), noise(length, 95)
	source := noise(2*MaxSize+5, 37)
	disk := &memoryDisk{b: make([]byte, Sectors*block.SectorSize)}
	v := &Volume{UnixNames: true}
	table := make([]byte, Memory)
	must := func(r Result) {
		f.Helper()
		if r != OK {
			f.Fatal(r)
		}
	}
	must(Format(disk))
	must(v.Mount(disk, table))
	for i := 0; i < length; i += BlockSize {
		end := min(i+BlockSize, length)
		must(v.Write([]byte(name), before[i:end], true))
		must(v.Write([]byte("other"), neighbour[i:end], true))
	}
	entry, r := v.Stat([]byte(name))
	must(r)
	must(v.SetMetadata(entry.Number, 0600, 1, 2, 3))
	pristine := bytes.Clone(disk.b)
	for i, at := range []int{0, 1, 511, BlockSize - 1, 8 * BlockSize, 35*BlockSize - 5, length - 1, length, length + 1, length + BlockSize} {
		f.Add(uint32(at), uint32(i*811), uint16(i), uint16(i*53), byte(i%4))
		f.Add(uint32(at), uint32(MaxSize+1), uint16(0), uint16(block.SectorSize), byte(0x80|i%4))
	}
	f.Fuzz(func(t *testing.T, pos, size uint32, cut, prefix uint16, mode byte) {
		at := int(pos) % (length + MaxSize)
		src := source[:int(size)%(len(source)+1)]
		end := max(length, at+len(src))
		switch mode & 3 {
		case 1: // replace and truncate
			end = at + len(src)
		case 2: // change only the size
			end, at, src = at, 0, nil
		case 3: // leave a zero-filled tail
			end += int(size%BlockSize) + 1
		}
		after := make([]byte, end)
		copy(after, before)
		copy(after[at:], src)
		d := &interruptedDisk{memoryDisk: disk, cut: 1 << 30, prefix: int(prefix) % (block.SectorSize + 1), isolated: mode&0x80 != 0}
		run := func() Result {
			copy(disk.b, pristine)
			want(t, v.Mount(d, table), OK)
			return v.Rewrite(entry.Number, uint64(at), src, uint64(end), 10)
		}
		want(t, run(), OK)
		content(t, v, name, after)
		if d.step < 2 {
			t.Fatal("missing publication or flush")
		}
		d.cut, d.step = d.step-int(cut)%d.step, 0
		want(t, run(), IOError)
		if !v.ReadOnly() || d.after != 0 {
			t.Fatal("write after failed publication", d.after)
		}
		want(t, v.Mount(disk, table), OK)
		if v.ReadOnly() || v.Damaged() {
			t.Fatal("damaged mount")
		}
		a, m, c := v.Times(entry.Number)
		if a != 1 {
			t.Fatal("changed access time", a)
		}
		switch {
		case m == 2 && c == 3:
			content(t, v, name, before)
		case m == 10 && c == 10:
			content(t, v, name, after)
		default:
			t.Fatal("mixed metadata", m, c)
		}
		content(t, v, "other", neighbour)
	})
}
