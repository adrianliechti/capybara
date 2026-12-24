package sata

import (
	"bytes"
	"strings"
	"testing"
)

// fakePort is a disk of 64 MiB behind a port. Times pass by looking at them.
type fakePort struct {
	t        *testing.T
	now      uint64
	reset    uint64 // when the last one was
	resets   int
	link     bool
	linkTime uint64 // after a reset
	spin     uint64
	kind     uint32
	identity [512]byte
	data     map[uint64][]byte
	fail     func(Command) Status
	commands []byte
	released string
}

func newPort(t *testing.T) *fakePort {
	p := &fakePort{t: t, link: true, kind: diskKind, data: map[uint64][]byte{}}
	p.word(83, 1<<14|1<<13|1<<10)
	p.word(101, 2) // 131072 sectors
	name := "FAKE DISK"
	for i := range 40 {
		c := byte(' ')
		if i < len(name) {
			c = name[i]
		}
		p.identity[54+i^1] = c
	}
	return p
}

func (p *fakePort) word(i int, v uint16) { p.identity[2*i], p.identity[2*i+1] = byte(v), byte(v>>8) }
func (p *fakePort) Reset()               { p.reset, p.resets = p.now, p.resets+1 }
func (p *fakePort) Linked() bool         { return p.link && p.now-p.reset >= p.linkTime }
func (p *fakePort) Milliseconds() uint64 { p.now++; return p.now }
func (p *fakePort) Wait()                { p.now += 10 }
func (p *fakePort) Release(ignore bool) {
	p.released = map[bool]string{true: "ignore", false: "again"}[ignore]
}

func (p *fakePort) Kind() uint32 {
	if p.now-p.reset < p.spin {
		return 0
	}
	return p.kind
}

func (p *fakePort) Run(c Command, data []byte) Status {
	p.commands = append(p.commands, c.Code)
	if p.Kind() == 0 || !p.Linked() {
		p.t.Fatal("a command for a port that is not ready")
	}
	if c.Code != identify && int(c.Count)*512 != len(data) {
		p.t.Fatalf("%d sectors for %d bytes", c.Count, len(data))
	}
	if p.fail != nil {
		if status := p.fail(c); status != Done {
			if status == Silent {
				p.now += c.Seconds * 1000
			}
			return status
		}
	}
	switch c.Code {
	case identify:
		copy(data, p.identity[:])
	case readDMA:
		for i := range uint64(c.Count) {
			copy(data[i*512:(i+1)*512], make([]byte, 512))
			copy(data[i*512:(i+1)*512], p.data[c.Sector+i])
		}
	case writeDMA:
		for i := range uint64(c.Count) {
			p.data[c.Sector+i] = bytes.Clone(data[i*512 : (i+1)*512])
		}
	}
	return Done
}

// start calls Start twice a second until something is known.
func start(p *fakePort) *Disk {
	k := new(Disk)
	p.Reset()
	k.Open(p)
	for range 1000 {
		if k.Start() || k.Problem() != "" || k.Gone() {
			break
		}
		p.now += 500
	}
	return k
}

func TestDisk(t *testing.T) {
	p := newPort(t)
	k := start(p)
	if !k.Ready() || k.Sectors() != 131072 || strings.TrimSpace(string(k.Model())) != "FAKE DISK" {
		t.Fatal(k.Problem(), k.Sectors(), string(k.Model()))
	}
	k.Narrow(100)
	src, dst := bytes.Repeat([]byte("sector.."), 128), make([]byte, 1024)
	if !k.Write(5, src) || !k.Flush() || !k.Read(5, dst) || !bytes.Equal(src, dst) || p.data[105] == nil || p.data[107] != nil {
		t.Fatal("wrong data or place")
	}
	if k.Read(131072-100, dst[:512]) || k.Read(131072-101, dst) || k.Read(0, dst[:100]) || k.Read(0, nil) {
		t.Fatal("a request beyond the disk")
	}
	if !k.Read(131072-101, dst[:512]) {
		t.Fatal("the last sector")
	}
	// An update also needs what is in front.
	if k.Size() != 131072 || !k.Whole(3, src, true) || p.data[3] == nil || !k.Whole(105, dst, false) || !bytes.Equal(src, dst) || k.Whole(131071, dst, false) {
		t.Fatal("not the whole disk")
	}
}

func TestEncode(t *testing.T) {
	var b [fisLength]byte
	(&Command{Code: readDMA, Sector: 0x665544332211, Count: 0x8877}).Encode(&b)
	want := [fisLength]byte{0x27, 0x80, 0x25, 0, 0x11, 0x22, 0x33, 0x40, 0x44, 0x55, 0x66, 0, 0x77, 0x88}
	if b != want {
		t.Fatalf("% x", b)
	}
}

func TestStart(t *testing.T) {
	for name, tc := range map[string]struct {
		change   func(p *fakePort)
		problem  string
		gone     bool
		released string
		seconds  uint64 // at least, and not much more
	}{
		"turns for 12 s":    {change: func(p *fakePort) { p.spin = 12000 }, seconds: 12},
		"a slow link":       {change: func(p *fakePort) { p.linkTime = 1500 }, seconds: 1},
		"never turns":       {change: func(p *fakePort) { p.spin = 1 << 40 }, problem: "it does not answer", seconds: 90},
		"nothing connected": {change: func(p *fakePort) { p.link = false }, gone: true, released: "again", seconds: 2},
		"a CD drive":        {change: func(p *fakePort) { p.kind = 0xeb140101 }, gone: true, released: "ignore"},
		"one bad answer": {change: func(p *fakePort) {
			p.fail = func(Command) Status {
				if p.resets < 2 {
					return Refused | 4
				}
				return Done
			}
		}},
		"no answer":              {change: func(p *fakePort) { p.fail = func(Command) Status { return Silent } }, problem: "it does not answer", seconds: 30},
		"4096 physical":          {change: func(p *fakePort) { p.word(106, 1<<14|1<<13|3) }},
		"4096 logical":           {change: func(p *fakePort) { p.word(106, 1<<14|1<<12); p.word(117, 2048) }, problem: "it does not have sectors of 512 bytes"},
		"no information on size": {change: func(p *fakePort) { p.word(106, 0xffff); p.word(117, 2048) }},
		"old":                    {change: func(p *fakePort) { p.word(83, 1<<14) }, problem: "it is too old, without addresses of 48 bits"},
		"without a size":         {change: func(p *fakePort) { p.word(101, 0) }, problem: "it is too old, without addresses of 48 bits"},
		"locked":                 {change: func(p *fakePort) { p.word(128, 7) }, problem: "it is locked with a password"},
		"with a password":        {change: func(p *fakePort) { p.word(128, 3) }},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPort(t)
			tc.change(p)
			k := start(p)
			if k.Problem() != tc.problem || k.Gone() != tc.gone || k.Ready() != (tc.problem == "" && !tc.gone) {
				t.Fatalf("problem %q, gone %v, ready %v", k.Problem(), k.Gone(), k.Ready())
			}
			if took := p.now / 1000; took < tc.seconds || took > tc.seconds+3 {
				t.Fatalf("it took %d s", took)
			}
			if tc.gone {
				if k.Close(); p.released != tc.released || !k.Gone() {
					t.Fatal(p.released)
				}
			}
		})
	}
}

// failing answers the first requests after the start with an error.
func failing(t *testing.T, statuses ...Status) (*fakePort, *Disk) {
	t.Helper()
	p := newPort(t)
	k := start(p)
	if !k.Ready() {
		t.Fatal(k.Problem())
	}
	p.commands, p.resets = nil, 0
	p.fail = func(Command) Status {
		if len(statuses) == 0 {
			return Done
		}
		status := statuses[0]
		statuses = statuses[1:]
		return status
	}
	return p, k
}

func TestErrors(t *testing.T) {
	b := make([]byte, 512)
	read := func(k *Disk) bool { return k.Read(7, b) }
	write := func(k *Disk) bool { return k.Write(7, b) }
	flush := func(k *Disk) bool { return k.Flush() }
	for name, tc := range map[string]struct {
		do       func(k *Disk) bool
		statuses []Status
		ok       bool
		tries    int
		resets   int
		problem  string
	}{
		"a bad sector":        {read, []Status{Refused | unreadable}, false, 1, 0, ""},
		"a sector not there":  {read, []Status{Refused | notFound}, false, 1, 0, ""},
		"refused once":        {read, []Status{Refused | 4}, true, 2, 0, ""},
		"always refused":      {write, []Status{Refused | 4, Refused | 4, Refused | 4}, false, 3, 0, ""},
		"a bad cable once":    {write, []Status{Broken}, true, 2, 1, ""},
		"a bad cable":         {write, []Status{Broken, Broken, Broken}, false, 3, 3, ""},
		"silent once":         {write, []Status{Silent}, true, 2, 1, ""},
		"silent":              {read, []Status{Silent, Silent}, false, 2, 1, "it does not answer any more"},
		"flush fails":         {flush, []Status{Refused | 4}, false, 1, 0, ""},
		"flush takes forever": {flush, []Status{Silent, Silent}, false, 2, 1, "it does not answer any more"},
	} {
		t.Run(name, func(t *testing.T) {
			p, k := failing(t, tc.statuses...)
			if ok := tc.do(k); ok != tc.ok || len(p.commands) != tc.tries || p.resets != tc.resets || k.Problem() != tc.problem || k.Gone() {
				t.Fatalf("%v after %d tries and %d resets, %q", ok, len(p.commands), p.resets, k.Problem())
			}
			// The next request works, or fails at once.
			before := p.now
			if ok := k.Read(8, b); ok != (tc.problem == "") || p.now-before > 1000 {
				t.Fatal(ok, p.now-before)
			}
			if p.now > 80000 {
				t.Fatal("it took too long")
			}
		})
	}
}

// A disk goes, during a request or between two.
func TestPull(t *testing.T) {
	b := make([]byte, 512)
	p, k := failing(t)
	p.fail = func(Command) Status { p.link = false; return Broken }
	if k.Read(7, b) || !k.Gone() || k.Ready() || k.Problem() != "" {
		t.Fatal("the disk is not gone")
	}
	if tries := len(p.commands); k.Write(7, b) || k.Flush() || len(p.commands) != tries {
		t.Fatal("a command for a disk that is gone")
	}
	k.Close()
	p, k = failing(t)
	for range 10 {
		p.now += 500
		if !k.Start() {
			t.Fatal("the disk is there")
		}
	}
	p.link = false
	p.now += 500
	if !k.Start() || k.Gone() {
		t.Fatal("a short break")
	}
	p.link = true
	p.now += 500
	k.Start()
	p.link = false
	for range 5 {
		p.now += 500
		k.Start()
	}
	if k.Start() || !k.Gone() {
		t.Fatal("the disk is not gone")
	}
	if k.Close(); p.released != "again" {
		t.Fatal(p.released)
	}
	// So does one that cannot be used.
	p, k = failing(t, Silent, Silent)
	if k.Read(7, b) || k.Problem() == "" {
		t.Fatal("the disk works")
	}
	p.link = false
	for range 5 {
		p.now += 500
		k.Start()
	}
	if !k.Gone() {
		t.Fatal("the disk is not gone")
	}
}

func TestPark(t *testing.T) {
	p, k := failing(t)
	if k.Park(); !bytes.Equal(p.commands, []byte{emptyIt, standby}) {
		t.Fatalf("% x", p.commands)
	}
}

// A disk that turned off starts again after the reset, or does not.
func TestRecover(t *testing.T) {
	b := make([]byte, 512)
	for _, tc := range []struct {
		spin    uint64
		ok      bool
		problem string
	}{{20000, true, ""}, {1 << 40, false, "it does not answer any more"}} {
		p, k := failing(t)
		began := p.now
		p.fail = func(Command) Status {
			p.spin, p.fail = tc.spin, nil
			return Broken
		}
		ok := k.Read(7, b)
		if took := p.now - began; ok != tc.ok || k.Problem() != tc.problem || took < 20000 || took > 40000 {
			t.Fatal(ok, k.Problem(), took)
		}
	}
}
