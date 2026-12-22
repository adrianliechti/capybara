package fs

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

type memoryDisk struct {
	b             []byte
	ro            bool
	failAt, steps int
}

func (d *memoryDisk) Sectors() uint64 { return uint64(len(d.b) / block.SectorSize) }
func (d *memoryDisk) ReadOnly() bool  { return d.ro }
func (d *memoryDisk) fail() bool {
	d.steps++
	return d.steps == d.failAt
}
func (d *memoryDisk) Read(lba uint64, dst []byte) bool {
	if !block.Valid(d.Sectors(), lba, len(dst)) || d.fail() {
		return false
	}
	copy(dst, d.b[lba*block.SectorSize:])
	return true
}
func (d *memoryDisk) Write(lba uint64, src []byte) bool {
	if d.ro || !block.Valid(d.Sectors(), lba, len(src)) {
		return false
	}
	dst := d.b[lba*block.SectorSize:]
	if d.fail() {
		// Tear the sector through the checksum, before its new contents.
		copy(dst, src[:4])
		return false
	}
	copy(dst, src)
	return true
}
func (d *memoryDisk) Flush() bool { return !d.ro && !d.fail() }

func want(t *testing.T, got, expected Result) {
	t.Helper()
	if got != expected {
		t.Fatalf("got %v, want %v", got, expected)
	}
}
func fresh(t *testing.T) (*Volume, *memoryDisk) {
	t.Helper()
	d := &memoryDisk{b: make([]byte, Sectors*block.SectorSize)}
	want(t, Format(d), OK)
	v := new(Volume)
	want(t, v.Mount(d), OK)
	return v, d
}
func content(t *testing.T, v *Volume, name string, expected []byte) {
	t.Helper()
	got, err := v.Read([]byte(name))
	want(t, err, OK)
	if !bytes.Equal(got, expected) {
		t.Fatalf("%q: got %d bytes, want %d", name, len(got), len(expected))
	}
}

func TestFiles(t *testing.T) {
	v, d := fresh(t)
	key := []byte("todo.txt")
	want(t, v.Touch(key), OK)
	content(t, v, "todo.txt", nil)
	for _, n := range []int{1, 511, 512, 513, 1023, 8193, MaxSize, 0} {
		b := bytes.Repeat([]byte{0xff, 0, 0x80}, n/3+1)[:n]
		want(t, v.Write(key, b, false), OK)
		want(t, v.Touch(key), OK)
		want(t, v.Mount(d), OK)
		content(t, v, "todo.txt", b)
	}
	want(t, v.Write(key, []byte("new"), true), OK)
	want(t, v.Write(key, []byte(" task"), true), OK)
	want(t, v.Rename(key, []byte("task")), OK)
	want(t, v.Mount(d), OK)
	content(t, v, "task", []byte("new task"))
	want(t, v.Remove(key), NotFound)
	want(t, v.Remove([]byte("task")), OK)
	want(t, v.Mount(d), OK)
	_, err := v.Read([]byte("task"))
	want(t, err, NotFound)
}

func TestLimits(t *testing.T) {
	v, d := fresh(t)
	for _, name := range []string{"", ".", "..", "/a", "dir/x", "a b", "\x00", "a\n", strings.Repeat("n", MaxName+1)} {
		want(t, v.Touch([]byte(name)), BadName)
	}
	key := []byte(strings.Repeat("n", MaxName))
	want(t, v.Touch(key), OK)
	for i := 1; i < MaxFiles; i++ {
		want(t, v.Write([]byte(fmt.Sprint(i)), []byte{byte(i)}, false), OK)
	}
	want(t, v.Touch([]byte("other")), Full)
	want(t, v.Rename(key, []byte("2")), Exists)
	want(t, v.Rename(key, []byte("bad name")), BadName)
	b := bytes.Repeat([]byte("abcd"), MaxSize/4)
	want(t, v.Write(key, b, false), OK)
	want(t, v.Write(key, []byte("!"), true), TooLarge)
	want(t, v.Write(key, append(b, '!'), false), TooLarge)
	want(t, v.Mount(d), OK)
	content(t, v, string(key), b)
	for i := 1; i < MaxFiles; i++ {
		content(t, v, fmt.Sprint(i), []byte{byte(i)})
	}
	want(t, v.Remove(key), OK)
	want(t, v.Touch([]byte("other")), OK)
}

func TestReadOnlyAndInvalidImages(t *testing.T) {
	v, d := fresh(t)
	a := []byte("a")
	want(t, v.Touch(a), OK)
	d.ro = true
	want(t, v.Mount(d), OK)
	want(t, v.Write(a, nil, false), ReadOnly)
	want(t, v.Rename(a, []byte("b")), ReadOnly)
	want(t, v.Remove(a), ReadOnly)
	content(t, v, "a", nil)
	d.failAt = d.steps + 2
	want(t, v.Mount(d), IOError)
	want(t, v.Remove(a), NoVolume)
	clear(d.b[:2*pageSize])
	want(t, v.Mount(d), Corrupt)
	d.b = d.b[:len(d.b)-block.SectorSize]
	want(t, v.Mount(d), TooSmall)
}

func TestInterruptedWrite(t *testing.T) {
	for fail := 1; fail <= 4; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			v, d := fresh(t)
			key := []byte("key")
			want(t, v.Write(key, []byte("first"), false), OK)
			d.failAt = d.steps + fail
			want(t, v.Write(key, []byte("second"), false), IOError)
			want(t, v.Remove(key), ReadOnly)
			content(t, v, "key", []byte("first"))
			want(t, v.Mount(d), OK)
			expected := "first"
			if fail == 4 {
				expected = "second"
			} // commit reached media before flush failed
			content(t, v, "key", []byte(expected))
			want(t, v.Write(key, []byte("!"), true), OK)
			content(t, v, "key", []byte(expected+"!"))
		})
	}
}

func TestCorruption(t *testing.T) {
	v, d := fresh(t)
	key := []byte("key")
	want(t, v.Write(key, []byte("before"), false), OK)
	want(t, v.Write(key, []byte("after"), false), OK)
	d.b[v.active*pageSize+99] ^= 1
	want(t, v.Mount(d), OK)
	content(t, v, "key", []byte("before"))
	d.b[v.pages[v.active].entry(0).sector()*block.SectorSize] ^= 1
	_, err := v.Read(key)
	want(t, err, BadData)
	want(t, v.Write(key, []byte("!"), true), BadData)
	if checksum(key) != crc32.ChecksumIEEE(key) {
		t.Fatal("unexpected CRC polynomial")
	}
}

func TestRejectInvalidRecordsEvenWithValidCRC(t *testing.T) {
	v, _ := fresh(t)
	want(t, v.Touch([]byte("a")), OK)
	want(t, v.Touch([]byte("b")), OK)
	for _, change := range []func(record){
		func(r record) { r[0] = 255 },
		func(r record) { r[1] = 64 },
		func(r record) { r[1] = 0 },
		func(r record) { r.setName([]byte("a")) },
		func(r record) { put32(r[4:], MaxSize+1) },
	} {
		p := v.pages[v.active]
		change(p.entry(1))
		p.seal(100)
		if p.valid() {
			t.Fatal("accepted invalid directory")
		}
	}
}

func TestAppendFromAnotherFile(t *testing.T) {
	v, _ := fresh(t)
	want(t, v.Write([]byte("a"), []byte("one"), false), OK)
	want(t, v.Write([]byte("b"), []byte("two"), false), OK)
	data, err := v.Read([]byte("b"))
	want(t, err, OK)
	want(t, v.Write([]byte("a"), data, true), OK)
	content(t, v, "a", []byte("onetwo"))
}
