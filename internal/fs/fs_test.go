package fs

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"slices"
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

// mount also mounts the store, if the disk has one.
func mount(v *Volume, d block.Device) Result {
	if err := v.Mount(d, make([]byte, Memory)); err != OK {
		return err
	}
	n := StoreChunks(d.Sectors())
	s := new(Store)
	if n == 0 || s.Mount(d, make([]byte, StoreMemory(n))) != OK {
		return OK
	}
	return v.Extend(s, make([]uint64, n*ExtendWords), make([]uint32, n))
}

func small(t *testing.T) (*Volume, *memoryDisk) {
	t.Helper()
	d := &memoryDisk{b: make([]byte, Sectors*block.SectorSize)}
	want(t, Format(d), OK)
	v := new(Volume)
	want(t, mount(v, d), OK)
	return v, d
}

// large has a store with a number of chunks.
func large(t *testing.T, chunks int) (*Volume, *memoryDisk) {
	t.Helper()
	d := &memoryDisk{b: make([]byte, (dataSector+chunks*chunkSectors)*block.SectorSize)}
	want(t, Format(d), OK)
	want(t, new(Store).Format(d), OK)
	v := new(Volume)
	want(t, mount(v, d), OK)
	return v, d
}

func content(t *testing.T, v *Volume, name string, expected []byte) {
	t.Helper()
	got, err := read(v, name)
	want(t, err, OK)
	if !bytes.Equal(got, expected) {
		t.Fatalf("%q: got %d bytes, want %d", name, len(got), len(expected))
	}
	if len(expected) <= MaxSize {
		got, err := v.Read([]byte(name))
		if err != OK || !bytes.Equal(got, expected) {
			t.Fatal(name, err)
		}
	}
	want(t, v.Verify([]byte(name)), OK)
}

func read(v *Volume, name string) ([]byte, Result) {
	f, err := v.Open([]byte(name))
	if err != OK {
		return nil, err
	}
	data := make([]byte, round(int(f.Size)))
	n, err := v.ReadAt(&f, 0, data)
	if err == OK && n != int(f.Size) {
		return nil, BadData
	}
	return data[:n], err
}

func names(v *Volume, dir string) string {
	number, err := v.Directory([]byte(dir))
	if err != OK {
		return err.String()
	}
	var list []string
	var last []byte
	for {
		e, ok := v.Next(number, last)
		if !ok {
			return strings.Join(list, " ")
		}
		last = append([]byte{}, e.Name...)
		list = append(list, string(e.Name))
	}
}

func noise(n int, seed uint64) []byte {
	r, b := rand.New(rand.NewPCG(seed, 1)), make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}

func TestFiles(t *testing.T) {
	t.Parallel()
	for name, make := range map[string]func() (*Volume, *memoryDisk){
		"small": func() (*Volume, *memoryDisk) { return small(t) },
		"large": func() (*Volume, *memoryDisk) { return large(t, 8) },
	} {
		t.Run(name, func(t *testing.T) {
			v, d := make()
			empty := v.FreeBytes()
			key := []byte("todo.txt")
			want(t, v.Touch(key), OK)
			content(t, v, "todo.txt", nil)
			for _, n := range []int{1, 511, 512, 513, 1023, 8193, MaxSize, MaxSize + 1, 1 << 20, 5<<18 + 5, 0} {
				b := noise(n, uint64(n))
				want(t, v.Write(key, b, false), OK)
				want(t, v.Touch(key), OK)
				content(t, v, "todo.txt", b)
				want(t, mount(v, d), OK)
				content(t, v, "todo.txt", b)
			}
			want(t, v.Write(key, []byte("new"), true), OK)
			want(t, v.Write(key, []byte(" task"), true), OK)
			want(t, v.Rename(key, []byte("task")), OK)
			want(t, mount(v, d), OK)
			content(t, v, "task", []byte("new task"))
			want(t, v.Remove(key), NotFound)
			want(t, v.Remove([]byte("/task")), OK)
			if got := v.FreeBytes(); got != empty {
				t.Fatalf("%d bytes are free, %d before", got, empty)
			}
			want(t, mount(v, d), OK)
			_, err := v.Read([]byte("task"))
			want(t, err, NotFound)
			if got := v.FreeBytes(); got != empty {
				t.Fatalf("%d bytes are free after a mount, %d before", got, empty)
			}
		})
	}
}

func TestDirectories(t *testing.T) {
	v, d := small(t)
	do := func(err Result) { t.Helper(); want(t, err, OK) }
	do(v.MakeDirectory([]byte("etc")))
	do(v.MakeDirectory([]byte("/etc/net")))
	do(v.Write([]byte("etc/net/dns"), []byte("9.9.9.9"), false))
	do(v.Write([]byte("etc/hosts"), []byte("a"), false))
	do(v.Write([]byte("hosts"), []byte("b"), false))
	do(mount(v, d))
	if got := names(v, "") + "|" + names(v, "etc/") + "|" + names(v, "/etc/net"); got != "etc hosts|hosts net|dns" {
		t.Fatal(got)
	}
	content(t, v, "/etc/hosts", []byte("a"))
	want(t, v.Remove([]byte("etc")), NotEmpty)
	want(t, v.Write([]byte("etc"), nil, false), IsDirectory)
	want(t, v.Touch([]byte("etc/none/x")), NotFound)
	want(t, v.Touch([]byte("hosts/x")), NotDirectory)
	want(t, v.MakeDirectory([]byte("hosts")), Exists)
	want(t, v.Rename([]byte("hosts"), []byte("etc/hosts")), Exists)
	want(t, v.Rename([]byte("etc"), []byte("etc/net/etc")), TooDeep)
	content(t, v, "etc/net/dns", []byte("9.9.9.9"))
	do(v.Rename([]byte("etc/net"), []byte("net")))
	content(t, v, "net/dns", []byte("9.9.9.9"))
	do(v.Remove([]byte("etc/hosts")))
	do(v.Remove([]byte("etc")))
	do(mount(v, d))
	if got := names(v, "/"); got != "hosts net" {
		t.Fatal(got)
	}
	path := "d"
	for range MaxDepth {
		do(v.MakeDirectory([]byte(path)))
		path += "/d"
	}
	want(t, v.MakeDirectory([]byte(path)), TooDeep)
	want(t, v.Rename([]byte("d"), []byte("net/d")), TooDeep)
	do(v.Touch([]byte(path)))
	do(mount(v, d))
	content(t, v, path, nil)
}

func TestLimits(t *testing.T) {
	t.Parallel()
	// Not all of them fit if each takes a block.
	some := func(i int) []byte {
		if i%4 != 0 {
			return nil
		}
		return []byte{byte(i)}
	}
	v, d := small(t)
	for _, name := range []string{"", ".", "..", "/", "//a", "../a", "a b", "\x00", "a\n", strings.Repeat("n", MaxName+1)} {
		want(t, v.Touch([]byte(name)), BadName)
	}
	want(t, v.MakeDirectory([]byte("a")), OK)
	for _, name := range []string{"a/", "a//b", "a/../a", "a/b c"} {
		want(t, v.Touch([]byte(name)), BadName)
	}
	want(t, v.Remove([]byte("a/")), BadName)
	want(t, v.Remove([]byte("a")), OK)
	key := []byte(strings.Repeat("n", MaxName))
	want(t, v.Touch(key), OK)
	for i := 1; i < MaxFiles; i++ {
		want(t, v.Write([]byte(fmt.Sprint(i)), some(i), false), OK)
	}
	want(t, v.Touch([]byte("other")), Full)
	want(t, v.MakeDirectory([]byte("other")), Full)
	want(t, v.Rename(key, []byte("2")), Exists)
	want(t, v.Rename(key, []byte("bad name")), BadName)
	b := noise(MaxSize, 1)
	want(t, v.Write(key, b, false), OK)
	want(t, v.Write(key, []byte("!"), true), OK)
	want(t, mount(v, d), OK)
	content(t, v, string(key), append(b, '!'))
	if got, err := v.Read(key); err != TooLarge || !bytes.Equal(got, b[:MaxSize]) {
		t.Fatal(len(got), err)
	}
	for i := 1; i < MaxFiles; i++ {
		content(t, v, fmt.Sprint(i), some(i))
	}
	want(t, v.Remove(key), OK)
	want(t, v.Touch([]byte("other")), OK)
	if count, limit, _ := v.Usage(); count != MaxFiles || limit != MaxFiles {
		t.Fatal(count, limit)
	}
	// Files in the back of the table stay when those before them go.
	want(t, v.Remove([]byte("other")), OK)
	for i := 1; i < MaxFiles-1; i++ {
		want(t, v.Remove([]byte(fmt.Sprint(i))), OK)
	}
	want(t, mount(v, d), OK)
	if got := names(v, ""); got != fmt.Sprint(MaxFiles-1) {
		t.Fatal(got)
	}
}

func TestFullDisk(t *testing.T) {
	t.Parallel()
	v, d := large(t, 8)
	keep := noise(100000, 3)
	want(t, v.Write([]byte("keep"), keep, false), OK)
	// A volume takes some of the same space.
	want(t, v.store.Create([]byte("disk"), DiskVolume, 2*ChunkSize), OK)
	empty := v.FreeBytes()
	disk := openStore(t, v.store, "disk")
	want(t, v.store.Write(disk, 0, make([]byte, 512)), OK)
	if got := v.FreeBytes(); got != empty-ChunkSize {
		t.Fatal(got, empty)
	}
	want(t, v.Write([]byte("big"), noise(int(empty), 4), false), NoSpace)
	want(t, v.Write([]byte("keep"), noise(int(empty), 4), true), NoSpace)
	if got := v.FreeBytes(); got != empty-ChunkSize {
		t.Fatal(got, empty)
	}
	content(t, v, "keep", keep)
	all := noise(int(empty-ChunkSize), 5)
	want(t, v.Write([]byte("big"), all, false), OK)
	if got := v.FreeBytes(); got != 0 {
		t.Fatal(got)
	}
	want(t, v.Write([]byte("more"), []byte{1}, false), NoSpace)
	// Volumes can take the last space while a file is written.
	for c := range v.handle.chunks {
		if !v.mapped(c) {
			want(t, v.transfer(homeBlocks+c*chunkBlocks, 0, make([]byte, BlockSize), true), NoSpace)
			break
		}
	}
	want(t, v.Touch([]byte("empty")), OK)
	want(t, mount(v, d), OK)
	content(t, v, "big", all)
	content(t, v, "keep", keep)
	want(t, v.Remove([]byte("big")), OK)
	if got := v.FreeBytes(); got != empty-ChunkSize {
		t.Fatal(got, empty)
	}
	if got := v.store.Free(); got != 4*ChunkSize { // the others have one each
		t.Fatal(got)
	}
}

// Nobody can open or remove the volume that has the files.
func TestStoreHidesFiles(t *testing.T) {
	v, _ := large(t, 4)
	name := []byte(filesName)
	_, err := v.store.Find(name)
	want(t, err, NotFound)
	want(t, v.store.Remove(name), NotFound)
	want(t, v.store.Create(name, DiskVolume, ChunkSize), BadName)
	want(t, v.store.Create([]byte("x"), FilesVolume, ChunkSize), BadName)
	if !validTable(v.store.table()) {
		t.Fatal("invalid table")
	}
}

// Data goes to the disk once, whatever the size of a file.
func TestStreaming(t *testing.T) {
	t.Parallel()
	d := newFlaky(24)
	want(t, Format(d), OK)
	want(t, new(Store).Format(d), OK)
	v := new(Volume)
	want(t, mount(v, d), OK)
	name, all := []byte("big"), noise(20<<20+77, 9)
	before, free := d.written, v.store.Free()
	want(t, v.Create(name, false), OK)
	for rest := all; len(rest) > 0; {
		n := min(len(rest), 32<<10+len(rest)%1000)
		want(t, v.Append(rest[:n]), OK)
		rest = rest[n:]
		_, err := v.Read(name)
		want(t, err, NotFound)
		want(t, v.Touch([]byte("other")), Busy)
	}
	want(t, v.Commit(), OK)
	if n := d.written - before; n > len(all)+2*ChunkSize {
		t.Fatalf("%d bytes written for %d", n, len(all))
	}
	before = d.written
	want(t, v.Write(name, []byte("end"), true), OK)
	if n := d.written - before; n > 2048 {
		t.Fatalf("%d bytes written to add 3", n)
	}
	all = append(all, "end"...)
	want(t, mount(v, d), OK)
	content(t, v, "big", all)
	want(t, v.Create(name, true), OK)
	want(t, v.Append(noise(1<<20, 1)), OK)
	v.Abort()
	content(t, v, "big", all)
	want(t, v.Remove(name), OK)
	if v.store.Free() != free {
		t.Fatal("the store did not get its space back")
	}
}

// Files that grow in turns get many extents, in slots of their own.
func TestExtents(t *testing.T) {
	t.Parallel()
	v, d := small(t)
	empty := v.FreeBytes()
	files := map[string][]byte{"a": nil, "b": nil, "c": nil}
	for i := range 110 {
		for _, name := range []string{"a", "b", "c"} {
			part := noise(BlockSize-i%2*700, uint64(i))
			want(t, v.Write([]byte(name), part, true), OK)
			files[name] = append(files[name], part...)
		}
		if i%10 == 9 {
			// What does not happen leaves the old extents alone.
			want(t, v.Create([]byte("a"), true), OK)
			want(t, v.Append(noise(200000, 5)), OK)
			v.Abort()
			want(t, mount(v, d), OK)
			for name, data := range files {
				content(t, v, name, data)
			}
		}
	}
	slots := 0
	for i := range v.slots() {
		if v.node(i)[0] == moreNode {
			slots++
		}
	}
	if slots < 6 {
		t.Fatalf("only %d slots with more extents", slots)
	}
	want(t, v.Write([]byte("a"), []byte("short"), false), OK)
	want(t, v.Remove([]byte("b")), OK)
	want(t, v.Remove([]byte("c")), OK)
	want(t, mount(v, d), OK)
	content(t, v, "a", []byte("short"))
	want(t, v.Remove([]byte("a")), OK)
	if got := v.FreeBytes(); got != empty {
		t.Fatal(got, empty)
	}
	for i := range v.slots() {
		if v.node(i)[0] != freeNode {
			t.Fatal("a slot is lost")
		}
	}
}

// The same, with the power going at each step of a change to such files.
func TestExtentsPowerLoss(t *testing.T) {
	t.Parallel()
	for op := range 3 {
		for count := inline - 1; count < inline+2*chained+2; count += 3 {
			for cut := 0; ; cut++ {
				d := newFlaky(1)
				d.sectors = Sectors
				want(t, Format(d), OK)
				v := new(Volume)
				want(t, mount(v, d), OK)
				var a, b []byte
				for i := range count {
					part := noise(BlockSize, uint64(i))
					want(t, v.Write([]byte("a"), part, true), OK)
					want(t, v.Write([]byte("b"), part[:9], true), OK)
					want(t, v.Write([]byte("gap"+fmt.Sprint(i%40)), part, false), OK)
					a, b = append(a, part...), append(b, part[:9]...)
				}
				after := append(append([]byte{}, a...), "more"...)
				d.budget = cut
				var err Result
				switch op {
				case 0:
					err = v.Write([]byte("a"), []byte("more"), true)
				case 1:
					after = []byte("short")
					err = v.Write([]byte("a"), after, false)
				case 2:
					after = nil
					err = v.Remove([]byte("a"))
				}
				done := err == OK
				d.powerCycle(rand.New(rand.NewPCG(uint64(cut), uint64(count))))
				want(t, mount(v, d), OK)
				got, err := read(v, "a")
				if err == OK {
					want(t, v.Verify([]byte("a")), OK)
				}
				if v.Damaged() || !(err == OK && !done && bytes.Equal(got, a)) && !(err == OK && after != nil && bytes.Equal(got, after)) && !(err == NotFound && after == nil) {
					t.Fatalf("operation %d with %d extents, cut at %d: %v, %d bytes", op, count, cut, err, len(got))
				}
				content(t, v, "b", b)
				if done {
					break
				}
			}
		}
	}
}

func TestReadOnlyAndInvalidImages(t *testing.T) {
	v, d := small(t)
	a := []byte("a")
	want(t, v.Touch(a), OK)
	d.ro = true
	want(t, mount(v, d), OK)
	want(t, v.Write(a, nil, false), ReadOnly)
	want(t, v.Rename(a, []byte("b")), ReadOnly)
	want(t, v.Remove(a), ReadOnly)
	want(t, v.MakeDirectory([]byte("b")), ReadOnly)
	content(t, v, "a", nil)
	d.failAt = d.steps + 2
	want(t, mount(v, d), IOError)
	want(t, v.Remove(a), NoVolume)
	clear(d.b[:2*BlockSize])
	want(t, mount(v, d), Corrupt)
	d.b = d.b[:len(d.b)-block.SectorSize]
	want(t, mount(v, d), TooSmall)
}

// One superblock is enough, since Mount repairs the other. Looking for it
// changes nothing.
func TestFound(t *testing.T) {
	_, d := small(t)
	before := bytes.Clone(d.b)
	v := new(Volume)
	if !v.Found(d) || !bytes.Equal(d.b, before) {
		t.Fatal("no volume, or a changed one")
	}
	clear(d.b[:BlockSize])
	if !v.Found(d) {
		t.Fatal("the second superblock does not count")
	}
	d.b[BlockSize+4] ^= 1
	if v.Found(d) || v.Found(&memoryDisk{b: before[:len(before)-block.SectorSize]}) {
		t.Fatal("found a volume that Mount refuses")
	}
}

// The mark for a disk next to the main one stays when a superblock comes back.
func TestBeside(t *testing.T) {
	_, d := small(t)
	for _, beside := range []bool{true, false} {
		want(t, (&Volume{Beside: beside}).Format(d), OK)
		for i := range 2 {
			clear(d.b[i*BlockSize:][:block.SectorSize])
			v := &Volume{Beside: !beside}
			if !v.Found(d) || v.Beside != beside {
				t.Fatal("wrong mark")
			}
			v.Beside = !beside
			want(t, mount(v, d), OK)
			if v.Beside != beside || !validSuper(d.b[i*BlockSize:]) || d.b[i*BlockSize+8] != d.b[(1-i)*BlockSize+8] {
				t.Fatal("wrong mark after a repair")
			}
		}
	}
}

// The kernel asks for files to start even if there is no disk.
func TestWithoutDisk(t *testing.T) {
	broken, d := small(t)
	want(t, broken.Touch([]byte("a")), OK)
	d.failAt = d.steps + 5 // some of the table is there
	want(t, mount(broken, d), IOError)
	for _, v := range []*Volume{new(Volume), broken} {
		a := []byte("a")
		if _, ok := v.Next(0, nil); ok {
			t.Fatal("found a file")
		}
		if count, limit, size := v.Usage(); count != 0 || limit != 0 || size != 0 {
			t.Fatal(count, limit, size)
		}
		for _, err := range []Result{v.Touch(a), v.Write(a, a, true), v.Remove(a), v.Rename(a, a), v.MakeDirectory(a), v.Create(a, false), v.Verify(a)} {
			want(t, err, NoVolume)
		}
		want(t, v.Append(a), NotFound)
		want(t, v.Commit(), NotFound)
		v.Abort()
		v.FreeBytes()
	}
}

func TestInterruptedWrite(t *testing.T) {
	for fail := 1; fail <= 4; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			v, d := small(t)
			key := []byte("key")
			want(t, v.Write(key, []byte("first"), false), OK)
			d.failAt = d.steps + fail
			want(t, v.Write(key, []byte("second"), false), IOError)
			want(t, v.Remove(key), ReadOnly)
			content(t, v, "key", []byte("first"))
			want(t, mount(v, d), OK)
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
	v, d := small(t)
	key := []byte("key")
	want(t, v.Write([]byte("near"), []byte("n"), false), OK) // in the same sector
	want(t, v.Write(key, []byte("before"), false), OK)
	want(t, v.Write(key, []byte("after"), false), OK)
	want(t, v.MakeDirectory([]byte("dir")), OK) // in the next one
	place := func(newer bool) int {
		copy := int(v.second[0] & 1)
		if !newer {
			copy = 1 - copy
		}
		return int(nodeSector(copy, 0)) * block.SectorSize
	}
	newest, other := place(true), place(false)
	d.b[newest+99] ^= 1
	want(t, mount(v, d), OK)
	content(t, v, "key", []byte("before"))
	start, _ := v.find(v.node(1), new(cursor), 0)
	d.b[start*BlockSize] ^= 1
	_, err := v.Read(key)
	want(t, err, BadData)
	want(t, v.Verify(key), BadData)
	d.b[other+99] ^= 1
	want(t, mount(v, d), OK)
	if !v.Damaged() || !v.ReadOnly() || names(v, "") != "dir" {
		t.Fatal("not aware of a lost sector:", names(v, ""))
	}
	want(t, v.Touch(key), ReadOnly)
	if checksum(key) != crc32.ChecksumIEEE(key) || update(checksum(key[:1]), key[1:]) != checksum(key) {
		t.Fatal("unexpected CRC polynomial")
	}
	// One superblock is enough, and the other comes back.
	v, d = small(t)
	want(t, v.Write(key, []byte("data"), false), OK)
	for i := range 2 {
		clear(d.b[i*BlockSize:][:block.SectorSize])
		want(t, mount(v, d), OK)
		content(t, v, "key", []byte("data"))
	}
}

// A checksum can be right and the contents still wrong.
func TestInvalidNodes(t *testing.T) {
	for i, change := range []func(v *Volume, a, b node){
		func(v *Volume, a, b node) { b[0] = 9 },
		func(v *Volume, a, b node) { b[1] = 255 },
		func(v *Volume, a, b node) { b[32] = '/' },
		func(v *Volume, a, b node) { put16(b[2:], 1) },     // a file
		func(v *Volume, a, b node) { put16(b[2:], 60000) }, // nothing
		func(v *Volume, a, b node) { b[0] = dirNode; put16(b[2:], 2) },
		func(v *Volume, a, b node) { put64(b[8:], ^uint64(0)) },
		func(v *Volume, a, b node) { put64(b[8:], 1<<30) },       // no such extents
		func(v *Volume, a, b node) { put32(b[nodeExtents:], 0) }, // superblock
		func(v *Volume, a, b node) { put32(b[nodeExtents:], tableFirst) },
		func(v *Volume, a, b node) { put32(b[nodeExtents:], u32(a[nodeExtents:])) },
		func(v *Volume, a, b node) { put32(b[nodeExtents:], homeBlocks) },
		func(v *Volume, a, b node) { put32(b[nodeExtents:], ^uint32(0)) },
		func(v *Volume, a, b node) {
			put64(b[8:], (inline+1)*BlockSize) // more extents in its own slot
			for e := range inline {
				put32(b[nodeExtents+e*8:], uint32(500+e))
				put32(b[nodeExtents+e*8+4:], 1)
			}
			put16(b[20:], 2)
		},
	} {
		v, d := small(t)
		want(t, v.Write([]byte("a"), []byte("one"), false), OK)
		want(t, v.Write([]byte("b"), []byte("two"), false), OK)
		change(v, v.node(0), v.node(1))
		want(t, v.writeNode(0), OK)
		want(t, mount(v, d), OK)
		if !v.Damaged() || names(v, "") != "a" {
			t.Fatalf("case %d: %q, damaged %v", i, names(v, ""), v.Damaged())
		}
		content(t, v, "a", []byte("one"))
	}
}

func TestAppendFromAnotherFile(t *testing.T) {
	v, _ := small(t)
	want(t, v.Write([]byte("a"), []byte("one"), false), OK)
	want(t, v.Write([]byte("b"), []byte("two"), false), OK)
	data, err := v.Read([]byte("b"))
	want(t, err, OK)
	want(t, v.Write([]byte("a"), data, true), OK)
	content(t, v, "a", []byte("onetwo"))
}

// A disk that grows gets volumes and room for large files.
func TestGrow(t *testing.T) {
	d := newFlaky(1)
	d.sectors = Sectors
	want(t, Format(d), OK)
	v := new(Volume)
	want(t, mount(v, d), OK)
	want(t, v.MakeDirectory([]byte("dir")), OK)
	data := noise(300000, 1)
	want(t, v.Write([]byte("dir/a"), data, false), OK)
	empty := v.FreeBytes()
	d.sectors = StoreSectors
	want(t, new(Store).Format(d), OK)
	want(t, mount(v, d), OK)
	content(t, v, "dir/a", data)
	if got := v.FreeBytes(); got != empty+ChunkSize {
		t.Fatal(got, empty)
	}
	// From 256 GiB on, the map of the files has a second chunk.
	d.sectors = dataSector + 300<<10*chunkSectors
	want(t, mount(v, d), OK)
	far := uint64(299 << 30)
	want(t, v.store.Write(&v.handle, far, data[:BlockSize]), OK)
	want(t, v.store.Flush(), OK)
	audit(t, v.store)
	want(t, mount(v, d), OK)
	audit(t, v.store)
	if v.store.Mapped(&v.handle, far) || v.store.Free() != v.store.Total()-2*ChunkSize {
		t.Fatal("space without a file is not free again")
	}
	content(t, v, "dir/a", data)
}

// Cut the power after any request. All that was done is there, and what was
// under way either happened or not. Volumes keep their data.
func TestPowerLoss(t *testing.T) {
	for part := range uint64(8) {
		t.Run(fmt.Sprint(part), func(t *testing.T) {
			t.Parallel()
			for seed := range uint64(40) {
				powerLoss(t, part*1000+seed)
			}
		})
	}
}

func powerLoss(t *testing.T, seed uint64) {
	paths := []string{"a", "b", "c", "dir", "dir/a", "dir/b", "dir/sub", "dir/sub/c"}
	r := rand.New(rand.NewPCG(seed, 11))
	d := newFlaky(6)
	if seed%3 == 0 {
		d.sectors = Sectors // without a store
	}
	want(t, Format(d), OK)
	if d.sectors != Sectors {
		want(t, new(Store).Format(d), OK)
	}
	v := new(Volume)
	want(t, mount(v, d), OK)
	// A directory has nil.
	model := map[string][]byte{}
	under := func(dir string) bool {
		for p := range model {
			if strings.HasPrefix(p, dir+"/") {
				return true
			}
		}
		return false
	}
	for range 4 { // and go on after it
		d.budget = 1 + r.IntN(120)
		var next map[string][]byte
		for {
			next = map[string][]byte{}
			for p, b := range model {
				next[p] = b
			}
			p := paths[r.IntN(len(paths))]
			old, exists := model[p]
			file := exists && old != nil
			var err Result
			switch n := r.IntN(10); {
			case n < 4: // replace
				size := []int{r.IntN(600), r.IntN(20000), r.IntN(900000)}[r.IntN(3)]
				b := noise(size, r.Uint64())
				if err = v.Write([]byte(p), b, false); err == OK || !exists || file {
					next[p] = b
				}
			case n < 7: // append
				b := noise(r.IntN(9000), r.Uint64())
				if err = v.Write([]byte(p), b, true); err == OK || !exists || file {
					next[p] = append(append([]byte{}, old...), b...)
				}
			case n == 7:
				if err = v.Remove([]byte(p)); exists && !under(p) {
					delete(next, p)
				}
			case n == 8:
				if err = v.MakeDirectory([]byte(p)); !exists {
					next[p] = nil
				}
			case n == 9:
				to := paths[r.IntN(len(paths))]
				err = v.Rename([]byte(p), []byte(to))
				if _, taken := model[to]; exists && !taken && !strings.HasPrefix(to, p+"/") {
					for q, b := range model {
						if q == p || strings.HasPrefix(q, p+"/") {
							delete(next, q)
							next[to+q[len(p):]] = b
						}
					}
				}
			}
			if d.budget == 0 {
				break
			}
			if err == OK {
				model = next
			} else if err == IOError || err == ReadOnly || err == BadData || err == Busy {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		d.powerCycle(r)
		want(t, mount(v, d), OK)
		if v.Damaged() {
			t.Fatalf("seed %d: damaged", seed)
		}
		got := map[string][]byte{}
		for i := range v.slots() {
			if n := v.node(i); n.named() {
				path := string(n.name())
				for dir := n.parent(); dir != 0; dir = v.node(dir - 1).parent() {
					path = string(v.node(dir-1).name()) + "/" + path
				}
				got[path] = nil
				if n[0] == fileNode {
					b, err := read(v, path)
					if err != OK || v.Verify([]byte(path)) != OK {
						t.Fatalf("seed %d: %s: %v", seed, path, err)
					}
					got[path] = append([]byte{}, b...)
				}
			}
		}
		if !equal(got, model) && !equal(got, next) {
			t.Fatalf("seed %d: the disk has %v, want %v or %v", seed, sizes(got), sizes(model), sizes(next))
		}
		model = got
	}
	// Nothing is lost.
	for _, p := range slices.Backward(paths) {
		if _, exists := model[p]; exists && !under(p) {
			want(t, v.Remove([]byte(p)), OK)
			delete(model, p)
		}
	}
	if len(model) == 0 && v.store != nil && v.store.Free() != v.store.Total()-ChunkSize { // for the map
		t.Fatalf("seed %d: chunks are lost", seed)
	}
}

func equal(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for p, x := range a {
		if y, ok := b[p]; !ok || !bytes.Equal(x, y) || (x == nil) != (y == nil) {
			return false
		}
	}
	return true
}

func sizes(m map[string][]byte) map[string]int {
	s := map[string]int{}
	for p, b := range m {
		if s[p] = len(b); b == nil {
			s[p] = -1
		}
	}
	return s
}

func TestPinnedRead(t *testing.T) {
	v, dev := small(t)
	file := []byte("updates/image")
	data := bytes.Repeat([]byte("x"), 2*block.SectorSize)
	want(t, v.MakeDirectory([]byte("updates")), OK)
	want(t, v.Write(file, data, false), OK)
	var f, other File
	want(t, v.Pin(file, &f), OK)
	want(t, v.Pin(file, &other), Busy)
	info, err := v.Stat(file)
	want(t, err, OK)
	want(t, v.Write(file, []byte("changed"), true), Busy)
	want(t, v.Rewrite(info.Number, 1, nil, 5, 0), Busy)
	want(t, v.SetAttributes(info.Number, 0600, 0), Busy)
	want(t, v.Remove(file), Busy)
	want(t, v.Rename(file, []byte("new")), Busy)
	want(t, v.Rename([]byte("updates"), []byte("moved")), Busy)
	temp := []byte("updates/another")
	want(t, v.Write(temp, data, false), OK)
	want(t, v.ReplaceFile(temp, file), Busy)
	want(t, v.Remove(temp), OK)
	got := make([]byte, len(data))
	n, err := v.ReadAt(&f, 0, got)
	want(t, err, OK)
	if n != len(data) || !bytes.Equal(got, data) {
		t.Fatal("lost the pinned contents")
	}
	v.Unpin(&f)
	want(t, v.Write(file, []byte("new"), false), OK)
	want(t, v.Pin(file, &f), OK)
	v.Unmount()
	want(t, mount(v, dev), OK)
	want(t, v.Pin(file, &other), OK)
	v.Unpin(&f)
	_, err = v.ReadAt(&f, 0, got)
	want(t, err, IOError)
	want(t, v.Remove(file), Busy)
	v.Unpin(&other)
	want(t, v.Remove(file), OK)
}
