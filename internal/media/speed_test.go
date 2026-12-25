package media

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/fs"
)

func TestRandomOrder(t *testing.T) {
	for mib := uint64(1); mib <= 64; mib++ {
		var visited [256]bool
		for _, i := range order(123) {
			page := scatteredPage(uint64(i), mib)
			if page >= mib*256 || page/mib != uint64(i) || visited[i] {
				t.Fatalf("duplicate or out-of-range page %d", page)
			}
			visited[i] = true
		}
	}
}

// The same workload as disk test /mnt/NAME 4. Host numbers measure the
// driver over a memory device. They deliberately exclude USB and flash.
func TestMediaThroughput(t *testing.T) {
	kinds := []string{"exFAT", "NTFS", "ext4", "APFS", "WFS2"}
	runs := 1
	compare := os.Getenv("MEDIA_RAM_RUNS")
	if compare != "" {
		n, err := strconv.Atoi(compare)
		if err != nil || n < 1 {
			t.Fatal("MEDIA_RAM_RUNS needs a positive integer")
		}
		runs = n
	}
	type row [4][]float64
	table := make([]row, len(kinds))
	for i := range runs {
		// Rotate the starting filesystem on each pass.
		for j := range kinds {
			k := (i + j) % len(kinds)
			t.Run(kinds[k], func(t *testing.T) {
				rates := memoryRates(t, kinds[k], compare != "")
				for phase, rate := range rates {
					table[k][phase] = append(table[k][phase], rate)
				}
			})
		}
	}
	if compare == "" || t.Failed() {
		return
	}
	t.Logf("RAM medians in decimal MB/s for 4 MiB files")
	t.Logf("%-6s %14s %14s %14s %14s %6s", "System", "64 KiB read", "64 KiB write", "4 KiB read", "4 KiB write", "Runs")
	for i, kind := range kinds {
		// A -run filter may exclude some or all numbered subtests.
		n := len(table[i][0])
		if n == 0 {
			continue
		}
		var med [4]float64
		for j, values := range table[i] {
			slices.Sort(values)
			med[j] = (values[(n-1)/2] + values[n/2]) / 2
		}
		t.Logf("%-6s %14.3f %14.3f %14.3f %14.3f %6d", kind, med[1], med[0], med[3], med[2], n)
	}
}

func memoryRates(t *testing.T, kind string, compare bool) (rates [4]float64) {
	t.Helper()
	var d *image
	var v *Volume
	var native *fs.Volume
	var test *fileTest
	out, base := "", strings.ToLower(kind)
	if !compare {
		out = os.Getenv("MEDIA_IMAGES")
		if kind == "APFS" {
			out, base = os.Getenv("MEDIA_APFS_OUT"), "APFS"
		}
	}
	if kind == "WFS2" {
		d = nativeImage(t)
		test, native = new(fileTest), nativeMount(t, d)
	} else {
		if out != "" && kind != "APFS" {
			b, err := os.ReadFile(filepath.Join(out, base+".img"))
			if err != nil {
				t.Fatal(err)
			}
			d = &image{data: b}
		} else {
			d = fixture(t, kind)
		}
		v = mount(t, d, kind)
		test = &v.fileTest
	}
	save := func(suffix string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(out, base+suffix), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if compare {
		// Finish collecting the preceding image outside the timed phases.
		runtime.GC()
	}
	count, writes, flushes := 0, -1, 0
	start := time.Now()
	clock := func() uint64 {
		if writes < 0 {
			// The first timed request follows exclusive file creation.
			writes, flushes = d.writes, d.flushes
		}
		return uint64(time.Since(start))
	}
	phases := [...]string{"sequential write", "sequential read", "random write", "random read"}
	r, left := test.measure(v, native, 4, testTime, clock, func(s Sample) {
		if count >= len(phases) || s.Operation != phases[count] || s.Ticks == 0 || s.Requests == 0 || s.Unit == 0 {
			t.Fatalf("bad measurement %d: %+v", count, s)
		}
		iops := float64(s.Requests) * 1e9 / float64(s.Ticks)
		rate := iops * float64(s.Unit)
		t.Logf("%-16s %4d x %2d KiB  %9.2f MiB/s  %9.0f IOPS  %10.3f MB/s  %5d writes %4d flushes", s.Operation, s.Requests, s.Unit>>10, rate/(1<<20), iops, rate/1e6, d.writes-writes, d.flushes-flushes)
		rates[count] = rate / 1e6
		count++
		if out != "" && s.Operation == "random write" {
			// An independent reader can inspect the live, fragmented
			// file before the final readback and deletion.
			save("-random.out", d.data)
			b := make([]byte, 4<<20)
			transferPattern(b, 0, 4, true, false)
			save("-random.expected", b)
		}
		writes, flushes = d.writes, d.flushes
		if s.Operation == "random read" {
			// Validate a cold mount before the original mount removes the file.
			var read func(uint64, []byte, uint64, []byte, uint64) (int, fs.Result)
			if kind == "WFS2" {
				native := nativeMount(t, d)
				if r := native.Verify([]byte(TestFile)); r != fs.OK {
					t.Fatal("cold checksum", r)
				}
				read = native.HostIO
			} else {
				read = mount(t, d, kind).HostIO
			}
			buf := make([]byte, 64<<10)
			for at := uint64(0); at < 4<<20; at += uint64(len(buf)) {
				n, r := read(fs.HostRead, []byte(TestFile), at, buf, testTime)
				if r != fs.OK || n != len(buf) || !transferPattern(buf, at, 4, true, true) {
					t.Fatalf("cold read at %d: %d bytes, %v", at, n, r)
				}
			}
		}
	})
	if r != fs.OK || left || count != 4 {
		t.Fatalf("test returned %s, leftover %t, %d samples", r, left, count)
	}
	if kind == "WFS2" {
		if _, r = nativeMount(t, d).Stat([]byte(TestFile)); r != fs.NotFound {
			t.Fatal("cleanup", r)
		}
		return rates
	}
	v = mount(t, d, kind)
	if _, r := v.lookup([]byte(TestFile)); r != fs.NotFound || v.ReadOnly() {
		t.Fatal("bad cleanup", r)
	}
	if out != "" {
		save("-cleaned.out", d.data)
	}
	if _, r := v.HostIO(fs.HostPut, []byte(TestFile), 0, []byte("user data"), testTime); r != fs.OK {
		t.Fatal(r)
	}
	before := d.writes
	if r, left := v.Measure(1, testTime, clock, nil); r != fs.Exists || left || d.writes != before {
		t.Fatal("test touched existing name", r)
	}
	if b, r := v.Read([]byte(TestFile)); r != fs.OK || string(b) != "user data" {
		t.Fatal("changed user data")
	}
	return rates
}

func nativeImage(t testing.TB) *image {
	t.Helper()
	d := &image{data: make([]byte, 32<<20)}
	if r := fs.Format(d); r != fs.OK {
		t.Fatal(r)
	}
	if r := new(fs.Store).Format(d); r != fs.OK {
		t.Fatal(r)
	}
	return d
}

func nativeMount(t testing.TB, d *image) *fs.Volume {
	t.Helper()
	v := new(fs.Volume)
	if r := v.Mount(d, make([]byte, fs.Memory)); r != fs.OK {
		t.Fatal(r)
	}
	n := fs.StoreChunks(d.Sectors())
	store := new(fs.Store)
	if r := store.Mount(d, make([]byte, fs.StoreMemory(n))); r != fs.OK {
		t.Fatal(r)
	}
	if r := v.Extend(store, make([]uint64, n*fs.ExtendWords), make([]uint32, n)); r != fs.OK || v.ReadOnly() {
		t.Fatal("native mount", r)
	}
	return v
}

// A deliberately incorrect read tests both the verifier and its cleanup.
type wrongRead struct {
	*image
	prefix  [32]byte
	faulted bool
}

func (d *wrongRead) Read(at uint64, b []byte) bool {
	if !d.image.Read(at, b) {
		return false
	}
	if !d.faulted && bytes.HasPrefix(b, d.prefix[:]) {
		b[len(b)-1] ^= 1
		d.faulted = true
	}
	return true
}

func TestMeasureFailures(t *testing.T) {
	img := fixture(t, "exFAT")
	v := mount(t, img, "exFAT")
	now := uint64(0)
	clock := func() uint64 { now++; return now }
	var b [pageSize]byte
	transferPattern(b[:], 0, 1, false, false)
	broken := &wrongRead{image: img, prefix: [32]byte(b[:32])}
	v.disk = broken
	if r, left := v.Measure(1, testTime, clock, nil); r != fs.BadData || left || !broken.faulted {
		t.Fatal("wrong data accepted", r, left)
	}
	if _, r := v.lookup([]byte(TestFile)); r != fs.NotFound {
		t.Fatal("missing cleanup", r)
	}
	// After an I/O error there can be no more writes, even to clean up.
	samples := 0
	if r, left := v.Measure(1, testTime, clock, func(s Sample) {
		samples++
		if s.Operation == "sequential read" {
			img.failWrite = img.writes + 1
		}
	}); r != fs.IOError || !left || !v.ReadOnly() || !v.Damaged() || samples != 2 || img.writes != img.failWrite {
		t.Fatal("unconfirmed cleanup hidden", r, left, img.writes, img.failWrite)
	}
}

type benchmarkDisk interface {
	HostIO(uint64, []byte, uint64, []byte, uint64) (int, fs.Result)
	ReadOnly() bool
}

func benchmarkMount(b testing.TB, d *image, kind string) benchmarkDisk {
	b.Helper()
	if kind == "WFS2" {
		return nativeMount(b, d)
	}
	return mount(b, d, kind)
}

// BenchmarkMediaIO isolates steady-state operations for CPU profiling.
// The end-to-end test above also times growth. Here the file is allocated
// before timing, and a fresh mount verifies every byte after the loop.
func BenchmarkMediaIO(b *testing.B) {
	for _, kind := range []string{"exFAT", "NTFS", "ext4", "APFS", "WFS2"} {
		for _, op := range []string{"SequentialRead", "SequentialWrite", "RandomRead", "RandomWrite"} {
			b.Run(kind+"/"+op, func(b *testing.B) {
				var d *image
				if kind == "WFS2" {
					d = nativeImage(b)
				} else {
					d = fixture(b, kind)
				}
				v := benchmarkMount(b, d, kind)
				path := []byte("profile")
				data := make([]byte, 64<<10)
				for at := uint64(0); at < 4<<20; at += uint64(len(data)) {
					transferPattern(data, at, 4, false, false)
					action := uint64(fs.HostAppend)
					if at == 0 {
						action = fs.HostCreate
					}
					if _, r := v.HostIO(action, path, 0, data, testTime); r != fs.OK {
						b.Fatal(r)
					}
				}
				action := uint64(fs.HostRead)
				if strings.HasSuffix(op, "Write") {
					action = fs.HostWrite
				}
				random := strings.HasPrefix(op, "Random")
				if random {
					data = data[:pageSize]
				}
				seq := order(0x67545)
				b.SetBytes(int64(len(data)))
				b.ReportAllocs()
				d.writes, d.flushes = 0, 0
				if ext, ok := v.(*Volume); ok {
					ext.invalidate()
				}
				i := uint64(0)
				for b.Loop() {
					offset := i % 64 * (64 << 10)
					if random {
						offset = scatteredPage(uint64(seq[i%256]), 4) * pageSize
					}
					if action == fs.HostWrite {
						put64(data, i)
					}
					if n, r := v.HostIO(action, path, offset, data, testTime+i); n != len(data) || r != fs.OK {
						b.Fatalf("request %d: %d %v", i, n, r)
					}
					i++
				}
				// b.Loop stops timing before the final checks. Reconstruct the
				// last write to every position, including short calibration runs.
				writes, flushes := d.writes, d.flushes
				v = benchmarkMount(b, d, kind)
				if native, ok := v.(*fs.Volume); ok {
					if r := native.Verify(path); r != fs.OK {
						b.Fatal("cold checksum", r)
					}
				}
				check := make([]byte, len(data))
				want := make([]byte, len(data))
				period := uint64(64)
				if random {
					period = 256
				}
				var position [1024]int
				if random {
					for j, k := range seq {
						position[scatteredPage(uint64(k), 4)] = j + 1
					}
				}
				for offset := uint64(0); offset < 4<<20; offset += uint64(len(data)) {
					transferPattern(want, offset, 4, false, false)
					slot := int(offset / uint64(len(data)))
					if random {
						slot = position[slot] - 1
					}
					if action == fs.HostWrite && slot >= 0 && uint64(slot) < i {
						last := uint64(slot) + (i-1-uint64(slot))/period*period
						copy(want, data)
						put64(want, last)
					}
					if n, r := v.HostIO(fs.HostRead, path, offset, check, 0); r != fs.OK || n != len(check) || !bytes.Equal(check, want) || v.ReadOnly() {
						b.Fatalf("remount after %d requests, offset %d: %d, %v", i, offset, n, r)
					}
				}
				b.ReportMetric(float64(writes)/float64(i), "writes/op")
				b.ReportMetric(float64(flushes)/float64(i), "flushes/op")
			})
		}
	}
}

// One tick per clock read makes each block call cost one tick.
// Each request also spans the two clock reads around each device call.
func TestProfile(t *testing.T) {
	for _, kind := range append([]string{"APFS"}, writable...) {
		t.Run(kind, func(t *testing.T) {
			d := fixture(t, kind)
			v := mount(t, d, kind)
			log := &requestLog{image: d}
			v.disk = log
			var ticks uint64
			clock := func() uint64 { ticks++; return ticks }
			phases := []string{"sequential write", "sequential read", "random write", "random read"}
			r, left := v.Profile(1, testTime, clock, func(s Sample) {
				if len(phases) == 0 || s.Operation != phases[0] {
					t.Fatalf("unexpected phase %q", s.Operation)
				}
				dev := s.Device
				total := dev.Reads + dev.Writes + dev.Flushes
				if s.Ticks != s.Requests+2*total || total == 0 || total > uint64(len(log.ops)) {
					t.Fatalf("inconsistent timing %+v, %d calls", s, len(log.ops))
				}
				// Only the very first phase is preceded by untimed file creation.
				if len(phases) < 4 && total != uint64(len(log.ops)) {
					t.Fatalf("missing calls %+v, have %d", s, len(log.ops))
				}
				var want Traffic
				for _, op := range log.ops[uint64(len(log.ops))-total:] {
					switch op.op {
					case 'r':
						want.Reads++
						want.ReadTicks++
					case 'w':
						want.Writes++
						want.WriteTicks++
					case 'f':
						want.Flushes++
						want.FlushTicks++
					}
				}
				write := strings.HasSuffix(s.Operation, "write")
				if dev != want || (dev.Writes > 0) != write || (dev.Flushes > 0) != write {
					t.Fatalf("got %+v, expected %+v", s, want)
				}
				phases = phases[1:]
				log.ops = log.ops[:0]
			})
			if r != fs.OK || left || len(phases) != 0 || v.clock != nil {
				t.Fatal(r, left, phases)
			}
			after := ticks
			if _, r := v.HostIO(fs.HostCreate, []byte(TestFile), 0, nil, testTime); r != fs.OK || ticks != after {
				t.Fatal("profile leaked", r)
			}
			if r, left := v.Profile(1, testTime, clock, nil); r != fs.Exists || left || v.clock != nil {
				t.Fatal("profile error", r, left)
			}
		})
	}
}
