package update_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/bootimage"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/recovery"
	. "github.com/adrianliechti/capybara/internal/update"
	"github.com/adrianliechti/capybara/test/firmware"
)

type sector = [block.SectorSize]byte

// disk loses its power at a write or a flush. Of the writes since the last
// flush, keep says which ones arrived.
type disk struct {
	t       *testing.T
	base    []byte
	written map[uint64]sector
	pending []write
	steps   int // until the power is lost, if above zero
	keep    func(i, n int) bool
	dead    bool
	allowed func(at uint64) bool
	flip    func(at uint64, dst []byte) // what a read gets wrong
}

type write struct {
	at   uint64
	data []byte
}

func (d *disk) Sectors() uint64 { return uint64(len(d.base)) / block.SectorSize }
func (d *disk) ReadOnly() bool  { return false }

func (d *disk) step() bool {
	if d.dead {
		return false
	}
	if d.steps > 0 {
		if d.steps--; d.steps == 0 {
			for i, w := range d.pending {
				if d.keep(i, len(d.pending)) {
					d.store(w)
				}
			}
			d.pending, d.dead = nil, true
			return false
		}
	}
	return true
}

func (d *disk) store(w write) {
	for i := 0; i < len(w.data); i += block.SectorSize {
		d.written[w.at+uint64(i/block.SectorSize)] = sector(w.data[i:])
	}
}

func (d *disk) Write(at uint64, src []byte) bool {
	if !block.Valid(d.Sectors(), at, len(src)) {
		d.t.Fatalf("write of %d bytes at %d", len(src), at)
	}
	for i := range uint64(len(src) / block.SectorSize) {
		if d.allowed != nil && !d.allowed(at+i) {
			d.t.Fatalf("write to sector %d", at+i)
		}
	}
	d.pending = append(d.pending, write{at, bytes.Clone(src)})
	return d.step()
}

func (d *disk) Flush() bool {
	if !d.step() {
		return false
	}
	for _, w := range d.pending {
		d.store(w)
	}
	d.pending = nil
	return true
}

func (d *disk) Read(at uint64, dst []byte) bool {
	if d.dead || !block.Valid(d.Sectors(), at, len(dst)) {
		return false
	}
	d.ReadAt(dst, int64(at*block.SectorSize))
	for _, w := range d.pending {
		for i := range w.data {
			if p := int64(w.at-at)*block.SectorSize + int64(i); p >= 0 && p < int64(len(dst)) {
				dst[p] = w.data[i]
			}
		}
	}
	if d.flip != nil {
		d.flip(at, dst)
	}
	return true
}

// ReadAt is for the firmware, which knows nothing of pending writes.
func (d *disk) ReadAt(dst []byte, at int64) (int, error) {
	for i := 0; i < len(dst); {
		n := uint64(at+int64(i)) / block.SectorSize
		from := int(uint64(at+int64(i)) % block.SectorSize)
		if s, ok := d.written[n]; ok {
			i += copy(dst[i:], s[from:])
		} else {
			i += copy(dst[i:min(len(dst), i+block.SectorSize-from)], d.base[at+int64(i):])
		}
	}
	return len(dst), nil
}

const stamp = 176

// version makes the content of a slot, whose kernel tells its version.
func version(t *testing.T, kind, name string) []byte {
	kernel := make([]byte, 300<<10)
	copy(kernel[4096:], strings.Repeat(name+"\n", (len(kernel)-4096)/(len(name)+1)))
	at := HeadSectors * block.SectorSize
	slot := append(make([]byte, at), kernel...)
	if kind == "pi" {
		part, places, err := bootimage.FAT32("CAPYBOOT", []bootimage.File{
			{Name: "kernel8.img", Data: kernel},
			{Name: "config.txt", Data: []byte("kernel=kernel8.img\n")},
			{Name: "start4.elf", Data: []byte("firmware")},
		}, SlotSectors, 2)
		if err != nil {
			t.Fatal(err)
		}
		slot, at = part, places[0]
	}
	if !Seal(slot, kind, name, uint32(at+stamp), A) {
		t.Fatal("no header")
	}
	return slot
}

type machine struct {
	t       *testing.T
	kind    string
	dev     *disk
	disk    Disk
	slot    int // that runs, with this version
	version string
	tryboot bool
	memory  []byte
}

func newMachine(t *testing.T, kind string) *machine {
	image, err := bootimage.Disk(nil, bootimage.FAT, bootimage.FAT, version(t, kind, "one"))
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, kind: kind, memory: make([]byte, Memory)}
	m.dev = &disk{t: t, base: image, written: map[uint64]sector{}}
	m.start(A, "one")
	return m
}

// start is a reset of the machine, after which this version has to run.
func (m *machine) start(slot int, name string) {
	m.t.Helper()
	m.reset()
	if m.slot != slot || m.version != name {
		m.t.Fatalf("version %q runs from slot %d, instead of %q from %d", m.version, m.slot, name, slot)
	}
}

func (m *machine) reset() {
	m.t.Helper()
	d := m.dev
	d.pending, d.dead, d.steps, d.allowed, d.flip = nil, false, 0, nil, nil
	var kernel []byte
	if m.kind == "pi" {
		got, err := firmware.Choose(d, "pi4", m.tryboot)
		if err != nil {
			m.t.Fatal(err)
		}
		if five, err := firmware.Choose(d, "pi5", m.tryboot); err != nil || five.Partition != got.Partition {
			m.t.Fatal("a Pi 5 starts something else", err)
		}
		m.tryboot = false
		m.slot, kernel = got.Partition-1, got.Kernel
	} else {
		m.slot, kernel = m.loader()
	}
	line, _, _ := strings.Cut(string(kernel[4096:]), "\n")
	m.version = line
	if want := strings.Repeat(line+"\n", (len(kernel)-4096)/(len(line)+1)); !strings.HasPrefix(string(kernel[4096:]), want) {
		m.t.Fatal("a version starts that is not complete")
	}
	slot, sum := binary.LittleEndian.Uint32(kernel[stamp:]), binary.LittleEndian.Uint32(kernel[stamp+4:])
	if int(slot) != m.slot || !Boots(d, m.slot, sum, m.memory) {
		m.t.Fatalf("the version in slot %d has the stamp %d, %#x", m.slot, slot, sum)
	}
	if problem := m.disk.Open(d, m.kind, m.slot, m.memory); problem != "" {
		m.t.Fatal(problem)
	}
	// The version that runs, and the file system around the deciding sector,
	// are never written.
	d.allowed = func(at uint64) bool {
		first := uint64(SlotStart + (B-m.slot)*SlotSectors)
		return at == StateSector || at >= first && at < first+SlotSectors
	}
}

// loader does what kernel/amd64/choose.c does.
func (m *machine) loader() (int, []byte) {
	var b sector
	var s State
	m.dev.ReadAt(b[:], StateSector*block.SectorSize)
	order := []int{A, B}
	if s.Decode(b[:]) {
		order = []int{s.Start, A + B - s.Start}
		if s.Once != 0 {
			order = []int{s.Once, s.Start}
			s.Once = 0
			s.Encode(b[:])
			m.dev.store(write{StateSector, b[:]})
		}
	}
	for _, slot := range order {
		at := int64(SlotStart+(slot-A)*SlotSectors) * block.SectorSize
		m.dev.ReadAt(b[:], at+HeaderSector*block.SectorSize)
		var h Header
		if !h.Read(b[:]) {
			continue
		}
		image := make([]byte, h.Size)
		m.dev.ReadAt(image, at)
		return slot, image[HeadSectors*block.SectorSize:]
	}
	m.t.Fatal("no version starts")
	return 0, nil
}

func fromFile(d *Disk, v *fs.Volume, install bool) (Header, string) {
	op := Check
	if install {
		op = Install
	}
	var j Job
	if problem := j.Start(d, v, op); problem != "" {
		return Header{}, problem
	}
	for {
		if more, problem := j.Step(); !more {
			return j.Header, problem
		}
	}
}

// send uploads a file and returns the first problem.
func (m *machine) send(file []byte) string {
	if problem := m.disk.Begin(bytes.Clone(file[HeaderSector*block.SectorSize:][:block.SectorSize])); problem != "" {
		return problem
	}
	for at := 0; at < len(file); at += block.MaxTransfer {
		part := bytes.Clone(file[at:min(at+block.MaxTransfer, len(file))])
		if problem := m.disk.Write(uint64(at), part); problem != "" {
			return problem
		}
	}
	return m.disk.Finish()
}

func (m *machine) install(file []byte) {
	m.t.Helper()
	if problem := m.send(file); problem != "" {
		m.t.Fatal(problem)
	}
	m.tryboot = true
}

func (m *machine) ok(problem string) {
	m.t.Helper()
	if problem != "" {
		m.t.Fatal(problem)
	}
}

func kinds(t *testing.T, f func(t *testing.T, kind string)) {
	for _, kind := range []string{"pi", "pc"} {
		t.Run(kind, func(t *testing.T) { f(t, kind) })
	}
}

func TestUpdate(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		m := newMachine(t, kind)
		if m.disk.Tried() || m.disk.Other().Size != 0 || m.disk.Switch() != "there is no other version" {
			t.Fatal("a new disk has another version")
		}
		// Two in a row, each of which works.
		for i, name := range []string{"two", "three"} {
			slot, old := B-i, m.version
			m.install(version(t, kind, name))
			m.start(slot, name)
			if !m.disk.Tried() || m.disk.State.Trial != slot || string(m.disk.Other().Version()) != old {
				t.Fatalf("not on trial: %+v", m.disk.State)
			}
			if problem := m.send(version(t, kind, "four")); !strings.Contains(problem, "on trial") {
				t.Fatalf("an update during the trial: %q", problem)
			}
			if problem := m.disk.Switch(); !strings.Contains(problem, "on trial") {
				t.Fatalf("a switch during the trial: %q", problem)
			}
			m.ok(m.disk.Keep())
			m.tryboot = true // somehow
			m.start(slot, name)
			if m.disk.Tried() || m.disk.State.Trial != 0 || len(m.disk.State.Failed.Bytes()) != 0 {
				t.Fatalf("not kept: %+v", m.disk.State)
			}
		}
		// Back by hand, which is a trial too.
		m.ok(m.disk.Switch())
		m.tryboot = true
		m.start(B, "two")
		m.start(A, "three")
		m.ok(m.disk.Drop(Why(&recovery.Record{}, recovery.Unknown, m.disk.State.Trial, false)))
		m.ok(m.disk.Switch())
		m.tryboot = true
		m.start(B, "two")
		m.ok(m.disk.Keep())
		m.start(B, "two")
	})
}

func TestTakenBack(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		m := newMachine(t, kind)
		m.install(version(t, kind, "two"))
		m.start(B, "two")
		// It crashes, so it does not keep itself.
		m.start(A, "one")
		if m.disk.Tried() || m.disk.State.Trial != B {
			t.Fatalf("%+v", m.disk.State)
		}
		last := &recovery.Record{State: recovery.Crashed, Slot: B, Size: 13}
		copy(last.Text[:], "Kernel panic\n")
		m.ok(m.disk.Drop(Why(last, last.State, B, false)))
		for range 2 {
			if s := m.disk.State; s.Trial != 0 || string(s.Failed.Bytes()) != "two" || string(s.Reason.Bytes()) != "it crashed. Kernel panic" {
				t.Fatalf("%q %q", s.Failed.Bytes(), s.Reason.Bytes())
			}
			m.start(A, "one")
		}
		// The same one again, which works now and clears the note.
		m.install(version(t, kind, "two"))
		m.start(B, "two")
		m.ok(m.disk.Keep())
		if len(m.disk.State.Failed.Bytes()) != 0 {
			t.Fatal("the note is still there")
		}
	})
}

func TestWhy(t *testing.T) {
	last := &recovery.Record{Slot: B, Size: 8, Message: 4}
	copy(last.Text[:], "old\nnew\n")
	for _, test := range []struct {
		end       uint32
		slot, try uint32
		dog       bool
		want      string
	}{
		{recovery.Unknown, B, 0, true, "the power was lost, or it did not get as far as its kernel"},
		{recovery.Ended, A, B, false, "it did not get as far as its kernel"},
		{recovery.Running, A, 0, false, "the machine restarted before it could try it"},
		{recovery.Crashed, B, 0, false, "it crashed. new"},
		{recovery.Running, B, 0, true, "it hung, and the watchdog reset the machine"},
		{recovery.Running, B, 0, false, "it hung, or somebody reset the machine"},
		{recovery.Ended, B, 0, false, "the machine was restarted or switched off during the trial"},
	} {
		last.Slot, last.Try = test.slot, test.try
		why := Why(last, test.end, B, test.dog)
		if string(why.Bytes()) != test.want {
			t.Errorf("%+v: %q", test, why.Bytes())
		}
	}
}

func TestRefused(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		m := newMachine(t, kind)
		good := version(t, kind, "two")
		change := func(at int) []byte {
			b := bytes.Clone(good)
			b[at] ^= 1
			return b
		}
		header := HeaderSector * block.SectorSize
		for name, test := range map[string]struct {
			file []byte
			want string
		}{
			"no update":     {make([]byte, 1<<20), "no update, or it is damaged"},
			"header":        {change(header + 40), "no update, or it is damaged"},
			"first sector":  {change(3), "checksum is wrong"},
			"before header": {change(header - 1), "checksum is wrong"},
			"middle":        {change(len(good) / 2), "checksum is wrong"},
			"end":           {change(len(good) - 1), "checksum is wrong"},
			"truncated":     {good[:len(good)-block.SectorSize], "incomplete"},
			"half":          {good[:len(good)/2/block.MaxTransfer*block.MaxTransfer], "incomplete"},
			"too long":      {append(bytes.Clone(good), make([]byte, block.MaxTransfer)...), "does not belong here"},
			"other machine": {version(t, map[string]string{"pi": "pc", "pc": "pi"}[kind], "two"), "another kind of machine"},
		} {
			if problem := m.send(test.file); !strings.Contains(problem, test.want) {
				t.Errorf("%s: %q", name, problem)
			}
			if problem := m.disk.Finish(); problem == "" {
				t.Errorf("%s: finished after all", name)
			}
			m.start(A, "one")
			if m.disk.State.Trial != 0 {
				t.Errorf("%s: on trial", name)
			}
		}
		// The disk has something else than what was written.
		m.dev.flip = func(at uint64, dst []byte) {
			if first := uint64(SlotStart + SlotSectors); at <= first+100 && at+uint64(len(dst)/block.SectorSize) > first+100 {
				dst[(first+100-at)*block.SectorSize] ^= 0x10
			}
		}
		if problem := m.send(good); !strings.Contains(problem, "checksum is wrong") {
			t.Fatalf("a bad disk: %q", problem)
		}
		m.start(A, "one")
		// Parts at the wrong place, or without a start.
		if m.disk.Write(0, make([]byte, 512)) == "" || m.disk.Finish() == "" {
			t.Fatal("a part without a start")
		}
		m.ok(m.disk.Begin(good[header:][:block.SectorSize]))
		if m.disk.Write(block.MaxTransfer, make([]byte, 512)) == "" {
			t.Fatal("a part that is too early")
		}
	})
}

// After a loss of power at any write, a complete version starts, and an update
// works again.
func TestPowerLoss(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		two, three := version(t, kind, "two"), version(t, kind, "three")
		m := newMachine(t, kind)
		m.install(two)
		m.start(B, "two")
		m.ok(m.disk.Keep())
		m.start(B, "two")
		start := m.dev.written
		actions := map[string]func() string{
			"install": func() string { return m.send(three) },
			"switch":  func() string { return m.disk.Switch() },
		}
		for name, action := range actions {
			for i, keep := range []func(i, n int) bool{
				func(i, n int) bool { return true },
				func(i, n int) bool { return false },
				func(i, n int) bool { return i == n-1 },
				func(i, n int) bool { return i%2 == 0 },
			} {
				tried := 0
				for steps := 1; ; steps++ {
					m.dev.written = map[uint64]sector{}
					for at, s := range start {
						m.dev.written[at] = s
					}
					m.tryboot = false
					m.start(B, "two")
					m.dev.keep, m.dev.steps = keep, steps
					problem := action()
					if !m.dev.dead {
						m.ok(problem)
						break
					}
					if problem == "" {
						t.Fatal("no error without power")
					}
					// A Pi has lost the flag for the other version with the power.
					m.reset()
					if m.slot == A {
						tried++
						if m.version != "three" && name == "install" || m.version != "one" && name == "switch" || m.disk.State.Start != B {
							t.Fatalf("%s %d/%d: %q runs, %+v", name, steps, i, m.version, m.disk.State)
						}
						m.start(B, "two")
					}
					if m.version != "two" || m.disk.Tried() {
						t.Fatalf("%s %d/%d: %q runs, %+v", name, steps, i, m.version, m.disk.State)
					}
					if m.disk.State.Trial != 0 {
						m.ok(m.disk.Drop(Why(&recovery.Record{}, recovery.Unknown, A, false)))
					}
					// What is left in the other slot is complete, or says nothing.
					if problem := m.disk.Switch(); problem != "" && problem != "there is no other version" {
						t.Fatalf("%s %d/%d: %s", name, steps, i, problem)
					}
					m.ok(m.disk.Drop(Text{}))
					m.install(three)
					m.start(A, "three")
				}
				if kind == "pi" && tried != 0 {
					t.Error("a Pi tried it without the flag")
				}
			}
		}
		// The write that keeps a version, and the one that drops it.
		for _, action := range []func() string{m.disk.Keep, func() string { return m.disk.Drop(Text{}) }} {
			for steps := 1; steps <= 2; steps++ {
				for _, arrives := range []bool{false, true} {
					m.dev.written = map[uint64]sector{}
					for at, s := range start {
						m.dev.written[at] = s
					}
					m.tryboot = false
					m.start(B, "two")
					m.install(three)
					m.start(A, "three")
					m.dev.keep, m.dev.steps = func(int, int) bool { return arrives }, steps
					if action() == "" {
						t.Fatal("no error without power")
					}
					m.reset()
					if m.version != "two" && m.version != "three" {
						t.Fatalf("%q runs", m.version)
					}
				}
			}
		}
	})
}

// Whatever happened to the sector that decides, something starts, and the
// version that then works puts it in order.
func TestDamagedState(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		for name, content := range map[string]string{"zeros": "", "noise": strings.Repeat("\xff\x00[", 170), "text": "boot_partition=9"} {
			m := newMachine(t, kind)
			m.install(version(t, kind, "two"))
			m.start(B, "two")
			m.ok(m.disk.Keep())
			var s sector
			copy(s[:], content)
			m.dev.written[StateSector] = s
			if name == "text" && kind == "pi" {
				continue // the firmware might stop, but nobody writes that
			}
			m.reset()
			if !m.disk.Tried() || m.disk.State.Start != 0 {
				t.Fatalf("%s: %+v", name, m.disk.State)
			}
			m.ok(m.disk.Keep())
			m.start(m.slot, m.version)
			if m.disk.Tried() {
				t.Fatalf("%s: still on trial", name)
			}
		}
	})
}

// The usual version does not start any more, and the firmware goes on with the
// other one.
func TestSelfHeal(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		m := newMachine(t, kind)
		m.install(version(t, kind, "two"))
		m.start(B, "two")
		m.ok(m.disk.Keep())
		for i := range uint64(HeadSectors) {
			m.dev.written[SlotStart+SlotSectors+i] = sector{}
		}
		m.start(A, "one")
		if !m.disk.Tried() || m.disk.State.Trial != 0 {
			t.Fatalf("%+v", m.disk.State)
		}
		m.ok(m.disk.Keep())
		if m.disk.State.Start != A || string(m.disk.State.Reason.Bytes()) != "it did not start any more" {
			t.Fatalf("%+v", m.disk.State)
		}
		m.start(A, "one")
	})
}

func TestOpen(t *testing.T) {
	m := newMachine(t, "pi")
	var s sector
	m.dev.ReadAt(s[:], RootSector*block.SectorSize)
	s[32+26]++ // the file starts elsewhere
	m.dev.written[RootSector] = s
	var d Disk
	if problem := d.Open(m.dev, "pi", A, m.memory); !strings.Contains(problem, "autoboot.txt") {
		t.Fatalf("%q", problem)
	}
	if Boots(m.dev, 0, 0, m.memory) || Boots(m.dev, 3, 0, m.memory) || Boots(m.dev, A, 1, m.memory) || Boots(m.dev, B, 0, m.memory) {
		t.Fatal("a version starts from a slot without it")
	}
}

func TestState(t *testing.T) {
	for start := A; start <= B; start++ {
		for other := 0; other <= B; other++ {
			s := State{Start: start, Once: other, Trial: other}
			s.Failed.AddText(strings.Repeat("v", 100))
			s.Reason.Add([]byte("a\x00b\xffc" + strings.Repeat("r", 100) + "\nnext"))
			var b sector
			s.Encode(b[:])
			var got State
			if !got.Decode(b[:]) || got.Start != s.Start || got.Once != s.Once || got.Trial != s.Trial ||
				!bytes.Equal(got.Failed.Bytes(), s.Failed.Bytes()) || !bytes.Equal(got.Reason.Bytes(), s.Reason.Bytes()) {
				t.Fatalf("%q", b[:])
			}
			for _, line := range strings.Split(string(b[:]), "\n") {
				if len(line) > 98 {
					t.Fatalf("the firmware cuts %q", line)
				}
			}
		}
	}
	var b sector
	(&State{Start: B}).Encode(b[:])
	want := "# Capybara starts B, once -, tries -.\n[all]\ntryboot_a_b=1\nboot_partition=3\n[tryboot]\nboot_partition=3\n"
	if got := strings.TrimRight(string(b[:]), "\n") + "\n"; got != want {
		t.Fatalf("%q", got)
	}
}

func TestTrial(t *testing.T) {
	run := func(works func(second uint64) bool) (int, uint64) {
		var trial Trial
		for s := uint64(1); ; s++ {
			if got := trial.Look(works(s)); got != Wait {
				return got, s
			}
			if s > 1000 {
				t.Fatal("it does not end")
			}
		}
	}
	for _, test := range []struct {
		works func(uint64) bool
		want  string
	}{
		{func(uint64) bool { return true }, "1 60"},
		{func(s uint64) bool { return s > 30 }, "1 90"},
		{func(s uint64) bool { return s != 50 }, "1 110"},
		{func(uint64) bool { return false }, "2 301"},
		{func(s uint64) bool { return s%30 != 0 }, "2 301"},
	} {
		result, after := run(test.works)
		if got := fmt.Sprint(result, after); got != test.want {
			t.Errorf("%s instead of %s", got, test.want)
		}
	}
}

// Staging is independent of the boot disk. A bad upload must leave both
// slots untouched, including the previous known-good version.
func TestFileUpdate(t *testing.T) {
	kinds(t, func(t *testing.T, kind string) {
		m := newMachine(t, kind)
		m.install(version(t, kind, "two"))
		m.start(B, "two")
		m.ok(m.disk.Keep())

		device := &disk{t: t, base: make([]byte, fs.Sectors*block.SectorSize), written: map[uint64]sector{}}
		v := new(fs.Volume)
		check := func(err fs.Result) {
			t.Helper()
			if err != fs.OK {
				t.Fatal(err)
			}
		}
		check(fs.Format(device))
		check(v.Mount(device, make([]byte, fs.Memory)))
		check(v.MakeDirectory([]byte("update")))
		path := []byte(Package)
		part := []byte(Package + ".part")
		good := version(t, kind, "three")
		check(v.Write(part, good, false))
		if _, reason := fromFile(&m.disk, v, true); !strings.Contains(reason, "no update at") {
			t.Fatal(reason)
		}
		other := "pi"
		if kind == "pi" {
			other = "pc"
		}
		bad := bytes.Clone(good)
		bad[len(bad)-1] ^= 1
		// A read-only check or an invalid file cannot write even one sector.
		m.dev.allowed = func(uint64) bool { return false }
		for _, c := range []struct {
			b    []byte
			want string
		}{
			{nil, "incomplete"},
			{good[:len(good)-1], "incomplete"},
			{good[:len(good)-512], "size"},
			{append(bytes.Clone(good), make([]byte, 512)...), "size"},
			{make([]byte, 16384), "damaged"},
			{bad, "checksum"},
			{version(t, other, "three"), "another kind"},
		} {
			check(v.Write(path, c.b, false))
			if _, problem := fromFile(&m.disk, v, true); !strings.Contains(problem, c.want) {
				t.Fatalf("got %q, wanted %q", problem, c.want)
			}
			check(v.Remove(path))
		}
		check(v.Rename(part, path))

		// The service can disappear between any two reads. Another
		// session can use unrelated paths, but cannot swap in a new file.
		var job Job
		m.ok(job.Start(&m.disk, v, Install))
		if more, problem := job.Step(); !more || problem != "" {
			t.Fatalf("expected an incremental read: %v %q", more, problem)
		}
		if job.Start(&m.disk, v, Switch) == "" || v.Rename(path, part) != fs.Busy {
			t.Fatal("concurrent change during verification")
		}
		check(v.Write([]byte("note"), []byte("live"), false))
		job.Cancel()
		check(v.Rename(path, part))
		check(v.Rename(part, path))
		h, problem := fromFile(&m.disk, v, false)
		m.ok(problem)
		if string(h.Version()) != "three" || string(m.disk.Other().Version()) != "one" || m.disk.State.Trial != 0 {
			t.Fatal("check changed the trial or boot slots")
		}
		m.dev.allowed = nil
		m.ok(job.Start(&m.disk, v, Install))
		// Losing the service during the copy also leaves the running
		// version alone. The file remains and can be retried.
		for m.disk.Other().Size != 0 {
			if more, problem := job.Step(); !more || problem != "" {
				t.Fatalf("expected to reach the copy: %v %q", more, problem)
			}
		}
		job.Cancel()
		if m.disk.State.Trial != 0 {
			t.Fatal("a partial copy requested a trial boot")
		}
		check(v.Rename(path, part))
		check(v.Rename(part, path))
		m.ok(job.Start(&m.disk, v, Install))
		for {
			more, problem := job.Step()
			m.ok(problem)
			if !more {
				break
			}
			check(v.Write([]byte("note"), []byte("live"), false))
		}
		if _, err := v.Stat(path); err != fs.NotFound {
			t.Fatal("the package could be applied twice", err)
		}
		m.tryboot = true
		m.start(A, "three")
		check(v.Write(path, good, false))
		if _, problem := fromFile(&m.disk, v, true); !strings.Contains(problem, "still on trial") {
			t.Fatal("overwrote the way back", problem)
		}
		if string(m.disk.Other().Version()) != "two" {
			t.Fatal("lost fallback")
		}
	})
}
