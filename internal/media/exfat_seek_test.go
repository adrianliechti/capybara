package media

import (
	"bytes"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

// Leave a one-cluster hole before a live file. The following large
// file must use the FAT even when all its later clusters are adjacent.
func exFATChain(t testing.TB) (*Volume, *image, []byte) {
	t.Helper()
	d := fixture(t, "exFAT")
	v := mount(t, d, "exFAT")
	call := func(op uint64, name string, buf []byte) {
		t.Helper()
		if _, r := v.HostIO(op, []byte(name), 0, buf, testTime); r != fs.OK {
			t.Fatal(r)
		}
	}
	call(fs.HostPut, "gap", []byte("gone"))
	call(fs.HostPut, "keep", []byte("other file"))
	call(fs.HostUnlink, "gap", nil)
	wanted := make([]byte, 4<<20)
	transferPattern(wanted, 0, 4, false, false)
	for i := 0; i < len(wanted); i += fs.MaxSize {
		op := uint64(fs.HostAppend)
		if i == 0 {
			op = fs.HostCreate
		}
		call(op, "chain", wanted[i:i+fs.MaxSize])
	}
	f, r := v.lookup([]byte("chain"))
	if r != fs.OK || f.ex.flat || f.size != uint64(len(wanted)) {
		t.Fatal("expected FAT chain", r, f.ex.flat, f.size)
	}
	return v, d, wanted
}

func TestExFATChainedAccess(t *testing.T) {
	v, d, wanted := exFATChain(t)
	name := []byte("chain")
	buf := make([]byte, 2*pageSize+19)
	for i := 0; i < 1000; i++ {
		at := (i*31337 + len(wanted) - len(buf)) % (len(wanted) - len(buf) + 1)
		if i%3 == 0 {
			for j := range buf {
				buf[j] = byte(i + j)
			}
			if n, r := v.HostIO(fs.HostWrite, name, uint64(at), buf, testTime); r != fs.OK || n != len(buf) {
				t.Fatal(i, r, n)
			}
			copy(wanted[at:], buf)
		} else {
			if n, r := v.HostIO(fs.HostRead, name, uint64(at), buf, 0); r != fs.OK || n != len(buf) || !bytes.Equal(buf, wanted[at:at+n]) {
				t.Fatal("bad read", i, r, n)
			}
		}
		if i%173 == 37 {
			v = mount(t, d, "exFAT")
		}
	}
	for _, size := range []int{3<<20 + 1, 2 * pageSize, 4 << 20} {
		if _, r := v.HostIO(fs.HostResize, name, uint64(size), nil, testTime); r != fs.OK {
			t.Fatal("resize", size, r)
		}
		if size > len(wanted) {
			wanted = append(wanted, make([]byte, size-len(wanted))...)
		}
		wanted = wanted[:size]
		n, r := v.HostIO(fs.HostRead, name, uint64(size-33), buf, 0)
		if r != fs.OK || n != 33 || !bytes.Equal(buf[:n], wanted[size-33:]) {
			t.Fatal("bad read after resize", r, n)
		}
	}
	v = mount(t, d, "exFAT")
	got := make([]byte, len(wanted))
	if n, r := v.HostIO(fs.HostRead, name, 0, got, 0); r != fs.OK || n != len(got) || !bytes.Equal(got, wanted) {
		t.Fatal("cold read", n, r)
	}
	if n, r := v.HostIO(fs.HostRead, []byte("keep"), 0, buf, 0); r != fs.OK || string(buf[:n]) != "other file" {
		t.Fatal("neighbour damaged")
	}
}

func BenchmarkExFATChain(b *testing.B) {
	for _, op := range []uint64{fs.HostRead, fs.HostWrite} {
		label := "RandomRead"
		if op == fs.HostWrite {
			label = "RandomWrite"
		}
		b.Run(label, func(b *testing.B) {
			v, d, data := exFATChain(b)
			name := []byte("chain")
			seq := order(123)
			buf := make([]byte, pageSize)
			b.ReportAllocs()
			b.SetBytes(pageSize)
			i := 0
			for b.Loop() {
				off := scatteredPage(uint64(seq[i%len(seq)]), 4) * pageSize
				n, r := v.HostIO(op, name, off, buf, testTime)
				if n != len(buf) || r != fs.OK {
					b.Fatal(i, n, r)
				}
				i++
			}
			if op == fs.HostWrite {
				for j := 0; j < min(i, len(seq)); j++ {
					at := scatteredPage(uint64(seq[j]), 4) * pageSize
					clear(data[at : at+pageSize])
				}
			}
			v = mount(b, d, "exFAT")
			got := make([]byte, len(data))
			if n, r := v.HostIO(fs.HostRead, name, 0, got, 0); r != fs.OK || n != len(got) || !bytes.Equal(got, data) {
				b.Fatal("cold read", n, r)
			}
		})
	}
}

// After dropping cached media pages, a seek must follow the on-disk
// links again. A cached position cannot bypass a newly broken chain.
func TestExFATSeekInvalidation(t *testing.T) {
	for _, op := range []uint64{fs.HostRead, fs.HostWrite} {
		v, d, data := exFATChain(t)
		key := []byte("chain")
		f, r := v.lookup(key)
		if r != fs.OK {
			t.Fatal(r)
		}
		buf := make([]byte, pageSize)
		off := uint64(len(data) - len(buf))
		if _, r = v.HostIO(fs.HostRead, key, off, buf, 0); r != fs.OK || v.ex.nseek == 0 {
			t.Fatal("unindexed chain", r)
		}
		before := d.writes
		put32(d.data[v.ex.fat+f.id*4:], uint32(f.id))
		v.invalidate()
		if _, r = v.HostIO(op, key, off, buf, testTime); r != fs.Corrupt || !v.Damaged() || d.writes != before {
			t.Fatalf("operation %d reused stale cursor: %v", op, r)
		}
	}
}
