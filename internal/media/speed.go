package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

const TestFile = ".capybara-disk-test"

type Sample struct {
	Operation             string
	Unit, Requests, Ticks uint64
	Device                Traffic
}

type Traffic struct {
	Reads, Writes, Flushes            uint64
	ReadTicks, WriteTicks, FlushTicks uint64
}

// Profile also measures time inside block requests. Keep the additional
// clock reads out of local CPU benchmarks.
func (v *Volume) Profile(mib, now uint64, clock func() uint64, report func(Sample)) (fs.Result, bool) {
	v.clock = clock
	r, left := v.Measure(mib, now, clock, report)
	v.clock = nil
	return r, left
}

// Choose one 4 KiB page from each of 256 equally sized regions and
// shuffle the regions with a fixed seed. No duplicate or unaligned I/O.
// The selected pages can be reconstructed during final verification.
func mix(x uint64) uint64 {
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

func scatteredPage(region, mib uint64) uint64 {
	return region*mib + mix(region+0x5a173)%mib
}

func order(seed uint64) [256]byte {
	var pages [256]byte
	for i := range pages {
		j := int(mix(seed+uint64(i)) % uint64(i+1))
		pages[i], pages[j] = pages[j], byte(i)
	}
	return pages
}

// Generate or verify one transfer without charging that work to the disk.
func transferPattern(b []byte, off, mib uint64, patched, verify bool) bool {
	for len(b) != 0 {
		salt := uint64(0x2942f3c8)
		if patched && off/pageSize == scatteredPage(off/pageSize/mib, mib) {
			salt = 0xc74b295d
		}
		for i := uint64(0); i < pageSize; i += 8 {
			x := mix(salt + off + i)
			if verify {
				if u64(b[i:]) != x {
					return false
				}
			} else {
				put64(b[i:], x)
			}
		}
		b, off = b[pageSize:], off+pageSize
	}
	return true
}

// Measure performs synchronous file I/O through the same path as SFTP.
// Create exclusively: even an old test file might belong to the user.
// Return left=true when a failure prevents confirmed cleanup.
func (v *Volume) Measure(mib, now uint64, clock func() uint64, report func(Sample)) (r fs.Result, left bool) {
	return v.fileTest.measure(v, nil, mib, now, clock, report)
}

// The native and external tests use the same request sizes, order and
// verification. Keep the name and transfer buffer off the kernel stack.
type fileTest struct {
	buffer   [fs.MaxSize]byte
	testName [len(TestFile)]byte
}

func (t *fileTest) measure(v *Volume, native *fs.Volume, mib, now uint64, clock func() uint64, report func(Sample)) (r fs.Result, left bool) {
	if clock == nil {
		return fs.Unsupported, false
	}
	if mib == 0 || mib > 64 || v != nil && v.System() == "APFS" && mib > 4 {
		return fs.TooLarge, false
	}
	request := v.HostIO
	if native != nil {
		request = native.HostIO
	}
	path := t.testName[:]
	copy(path, TestFile)
	if _, r = request(fs.HostCreate, path, 0, nil, now); r != fs.OK {
		return r, r == fs.IOError
	}
	for step, name := range [...]string{"sequential write", "sequential read", "random write", "random read", "verify"} {
		write, random := step == 0 || step == 2, step == 2 || step == 3
		seq := order(0x67543 + uint64(step))
		op := uint64(fs.HostRead)
		if write {
			op = fs.HostWrite
		}
		s := Sample{Operation: name, Unit: block.MaxTransfer, Requests: (mib << 20) / block.MaxTransfer}
		if random {
			s.Unit, s.Requests = pageSize, 256
		}
		buf := t.buffer[:s.Unit]
		if v != nil {
			v.traffic = Traffic{}
			v.invalidate()
		}
		for i := uint64(0); i < s.Requests; i++ {
			off := i * s.Unit
			if random {
				off = scatteredPage(uint64(seq[i]), mib) * pageSize
			}
			if write {
				transferPattern(buf, off, mib, random, false)
			}
			start := clock()
			var n int
			n, r = request(op, path, off, buf, now)
			s.Ticks += clock() - start
			if r != fs.OK {
				break
			}
			if uint64(n) != s.Unit || !write && !transferPattern(buf, off, mib, step >= 2, true) {
				r = fs.BadData
				break
			}
		}
		if r != fs.OK {
			break
		}
		if step < 4 && report != nil {
			if v != nil {
				s.Device = v.traffic
			}
			report(s)
		}
	}
	if r == fs.OK && native != nil {
		r = native.Verify(path)
	}
	_, cleanup := request(fs.HostUnlink, path, 0, nil, now)
	if r == fs.OK {
		r = cleanup
	}
	return r, cleanup != fs.OK
}
