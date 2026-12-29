package usb

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/adrianliechti/capybara/internal/block"
)

var _ block.Device = (*Disk)(nil)

// fakeDisk is a stick on a controller, as strict as the specification. It can
// misbehave once in any phase of a command.
type fakeDisk struct {
	present, changed                  bool
	disk                              map[uint64][512]byte
	last                              uint64
	sector                            uint32
	kind                              byte // of device, from INQUIRY
	protected                         bool
	noFlush                           bool
	flushError, writeBack, descriptor bool
	config                            []byte

	state    int // what comes next
	tag      uint32
	op       byte
	in       bool
	at       uint64
	want     int // that the host wants to move
	reply    []byte
	status   byte
	residue  uint32
	sense    [3]byte
	halted   [2]bool // OUT and IN, for the device
	stopped  [2]bool // and for the controller
	hung     bool
	dead     bool // resets do not help
	resets   int
	commands []byte
	waits    int
	notReady int // answers until it is ready
	deaf     int // resets until it answers at all
	plugged  int // resets of its port
	faults   []fault
}

type fault struct {
	op    byte
	phase int
	kind  string
}

const (
	inCommand = iota
	inData
	inStatus
)

func newFakeDisk(sectors uint64) *fakeDisk {
	return &fakeDisk{present: true, disk: map[uint64][512]byte{}, last: sectors - 1, sector: 512, config: diskConfig(0x50, 512)}
}

func diskConfig(protocol byte, packet uint16) []byte {
	return []byte{9, 2, 32, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 2, 8, 6, protocol, 0,
		7, 5, 0x81, 2, byte(packet), byte(packet >> 8), 0, 7, 5, 2, 2, byte(packet), byte(packet >> 8), 0}
}

func (h *fakeDisk) Delay(ms uint32)             { h.waits += int(ms) }
func (h *fakeDisk) Connected(byte) (bool, bool) { return h.present, h.changed }
func (h *fakeDisk) Reset(byte) Speed {
	h.changed, h.state, h.hung = false, 0, false
	h.plugged++
	return High
}
func (h *fakeDisk) Release(*Device)        {}
func (h *fakeDisk) Address(*Device) bool   { h.deaf--; return h.deaf < 0 }
func (h *fakeDisk) Configure(*Device) bool { h.halted, h.stopped = [2]bool{}, [2]bool{}; return true }
func (h *fakeDisk) Restart(_ *Device, ep *Endpoint) bool {
	h.stopped[ep.Address>>7] = false
	return true
}

func (h *fakeDisk) Control(_ *Device, r Request, b []byte) int {
	if !h.present {
		return Failed
	}
	switch {
	case r == Request{0x80, 6, 0x100, 0}:
		return copy(b, []byte{18, 1, 0, 2, 0, 0, 0, 64, 1, 2, 3, 4, 0, 1, 0, 0, 0, 1})
	case r == Request{0x80, 6, 0x200, 0}:
		return copy(b, h.config)
	case r == Request{0, 9, 1, 0}:
		return 0
	case r == Request{0x21, 0xff, 0, 0}:
		h.resets++
		if h.dead {
			return Failed
		}
		h.state, h.hung = inCommand, false
		return 0
	case r.Type == 2 && r.Code == 1 && r.Value == 0:
		h.halted[r.Index>>7] = false
		return 0
	}
	return Failed
}

func (h *fakeDisk) fault(phase int) string {
	if len(h.faults) != 0 && h.faults[0].op == h.op && h.faults[0].phase == phase {
		kind := h.faults[0].kind
		h.faults = h.faults[1:]
		return kind
	}
	return ""
}

func (h *fakeDisk) stall(side byte) int {
	h.halted[side], h.stopped[side] = true, true
	return Stalled
}

func (h *fakeDisk) Transfer(_ *Device, ep *Endpoint, b []byte, wait bool) int {
	side := ep.Address >> 7
	if h.stopped[side] {
		panic("a transfer on an endpoint that is halted")
	}
	if !h.present || h.hung || h.dead {
		h.waits += 500
		return Again
	}
	if h.halted[side] {
		return h.stall(side)
	}
	if h.state == inCommand {
		if side != 0 {
			return h.hang()
		}
		return h.command(b)
	}
	kind := h.fault(h.state)
	switch kind {
	case "unplug":
		h.present = false
		return Again
	case "hang":
		return h.hang()
	case "stall":
		if h.state == inData {
			h.state, h.residue, h.status = inStatus, uint32(h.want), refused
			h.sense = [3]byte{4}
		}
		return h.stall(side)
	case "empty":
		return 0
	}
	if h.state == inData {
		h.state = inStatus
		if len(b) != h.want || (side == 1) != h.in {
			panic("a transfer that does not fit the command")
		}
		n := h.want
		if h.in {
			n = copy(b, h.reply)
		} else {
			for i := 0; i < n; i += 512 {
				h.disk[h.at+uint64(i/512)] = [512]byte(b[i:])
			}
		}
		if kind == "short" {
			n = n / 2 &^ 511
		}
		h.residue = uint32(h.want - n)
		if kind == "miscount" {
			h.residue = 7
		}
		if h.in && n < h.want && n%512 == 0 && kind != "short" {
			return h.stall(1) // it has nothing more
		}
		return n
	}
	if side == 0 {
		return h.hang() // it expects to be asked for the status
	}
	h.state = inCommand
	csw := binary.LittleEndian.AppendUint32(nil, 0x53425355)
	csw = binary.LittleEndian.AppendUint32(csw, h.tag)
	csw = binary.LittleEndian.AppendUint32(csw, h.residue)
	csw = append(csw, h.status)
	switch kind {
	case "tag":
		csw[4]++
	case "signature":
		csw[0]++
	case "phase":
		csw[12] = broken
	case "short":
		csw = csw[:5]
	}
	return copy(b, csw)
}

func (h *fakeDisk) hang() int {
	h.hung = true
	h.waits += 500
	return Again
}

func (h *fakeDisk) command(b []byte) int {
	if len(b) != 31 || binary.LittleEndian.Uint32(b) != 0x43425355 || b[13] != 0 || b[14] < 6 || b[14] > 16 {
		return h.hang()
	}
	cdb := b[15 : 15+b[14]]
	h.tag, h.want, h.in, h.op = binary.LittleEndian.Uint32(b[4:]), int(binary.LittleEndian.Uint32(b[8:])), b[12] == 0x80, cdb[0]
	switch h.fault(inCommand) {
	case "unplug":
		h.present = false
		return Again
	case "hang":
		return h.hang()
	case "stall":
		return h.stall(0)
	}
	h.commands = append(h.commands, h.op)
	h.reply, h.status, h.residue = nil, passed, 0
	refuse := func(key, code, qualifier byte) {
		h.status, h.sense = refused, [3]byte{key, code, qualifier}
	}
	count := 0
	switch h.op {
	case 0x00:
		if h.notReady != 0 {
			h.notReady--
			refuse(notReady, starting, 1)
		} else if h.sense[0] == attention {
			refuse(h.sense[0], h.sense[1], h.sense[2])
		}
	case 0x03:
		h.reply = []byte{0x70, 0, h.sense[0], 0, 0, 0, 0, 10, 0, 0, 0, 0, h.sense[1], h.sense[2], 0, 0, 0, 0}
		if h.descriptor {
			h.reply = []byte{0x72, h.sense[0], h.sense[1], h.sense[2], 0, 0, 0, 0}
		}
		h.sense = [3]byte{}
	case 0x12:
		h.reply = append([]byte{h.kind, 0x80, 4, 2, 31, 0, 0, 0}, "Vendor  Fake Disk \x00     1.00"...)[:36]
	case 0x1a:
		h.reply = []byte{3, 0, 0, 0}
		if h.writeBack {
			h.reply = []byte{12, 0, 0, 0, 0x41, 1, 0, 1, 0, 8, 2, 4, 0}
		}
		if h.protected {
			h.reply[2] = 0x80
		}
	case 0x1b:
		h.notReady = 0
	case 0x25:
		h.reply = make([]byte, 8)
		binary.BigEndian.PutUint32(h.reply, uint32(min(h.last, 0xffffffff)))
		binary.BigEndian.PutUint32(h.reply[4:], h.sector)
	case 0x9e:
		h.reply = make([]byte, 32)
		binary.BigEndian.PutUint64(h.reply, h.last)
		binary.BigEndian.PutUint32(h.reply[8:], h.sector)
	case 0x35:
		if h.flushError {
			refuse(4, 0x44, 0)
		} else if h.noFlush {
			refuse(5, 0x20, 0)
		}
	case 0x28, 0x2a:
		h.at, count = uint64(binary.BigEndian.Uint32(cdb[2:])), int(binary.BigEndian.Uint16(cdb[7:]))
	case 0x88, 0x8a:
		h.at, count = binary.BigEndian.Uint64(cdb[2:]), int(binary.BigEndian.Uint32(cdb[10:]))
	default:
		refuse(5, 0x20, 0)
	}
	if count != 0 {
		if count*int(h.sector) != h.want || h.at+uint64(count)-1 > h.last || h.in != (h.op&15 == 8) {
			panic("a bad request for sectors")
		}
		h.at *= uint64(h.sector) / 512
		if h.in {
			for i := range h.want / 512 {
				sector := h.disk[h.at+uint64(i)]
				h.reply = append(h.reply, sector[:]...)
			}
		}
	}
	h.state = inStatus
	if h.want != 0 {
		h.state = inData
	}
	if h.status == refused && h.want != 0 {
		h.reply = nil
	}
	return len(b)
}

// plug connects the disk and starts it.
func plug(t *testing.T, h *fakeDisk) (*Bus, *Disk) {
	t.Helper()
	b, k := new(Bus), new(Disk)
	b.Scan(h, 1)
	d := b.NextDisk()
	if d == nil || b.Errors != 0 {
		t.Fatalf("no disk, %d errors", b.Errors)
	}
	k.Open(d)
	if b.NextDisk() != nil {
		t.Fatal("the disk is there twice")
	}
	return b, k
}

func started(t *testing.T, h *fakeDisk) (*Bus, *Disk) {
	t.Helper()
	b, k := plug(t, h)
	if !k.Start() {
		t.Fatalf("the disk does not start: %q", k.Problem())
	}
	h.commands, h.waits = nil, 0
	return b, k
}

func pattern(size int, seed byte) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i/512) + byte(i) ^ seed
	}
	return b
}

func TestDisk(t *testing.T) {
	for _, sectors := range []uint64{1000, 1 << 32, 1<<32 + 5000} {
		h := newFakeDisk(sectors)
		_, k := started(t, h)
		if k.Sectors() != sectors || k.ReadOnly() || string(k.Name[:]) != "Vendor  Fake Disk       " {
			t.Fatalf("%d sectors, name %q", k.Sectors(), k.Name)
		}
		data := pattern(block.MaxTransfer, 1)
		for _, sector := range []uint64{0, 77, sectors - 128} {
			got := make([]byte, len(data))
			if !k.Write(sector, data) || !k.Read(sector, got) || !bytes.Equal(got, data) || !k.Flush() {
				t.Fatalf("no data at %d of %d", sector, sectors)
			}
		}
		if k.Write(sectors-127, data) || k.Read(sectors, data[:512]) || k.Read(0, data[:100]) {
			t.Fatal("a transfer outside of the disk")
		}
		wide := bytes.ContainsAny(h.commands, "\x88\x8a")
		if wide != (sectors > 1<<32) {
			t.Fatalf("commands %x for %d sectors", h.commands, sectors)
		}
		k.Narrow(100)
		if got := make([]byte, 512); k.Sectors() != sectors-100 || !k.Read(0, got) || !bytes.Equal(got, data[23*512:24*512]) {
			t.Fatal("a wrong part of the disk")
		}
	}
}

func TestDiskLargeLogicalSectors(t *testing.T) {
	for _, size := range []uint32{1024, 2048, 4096} {
		const blocks = 1<<32 + 256
		h := newFakeDisk(blocks)
		h.sector = size
		_, k := started(t, h)
		per := uint64(size / 512)
		if k.Sectors() != blocks*per || k.LogicalSectorSize() != uint64(size) {
			t.Fatal("wrong capacity", k.Sectors(), k.LogicalSectorSize())
		}
		for _, at := range []uint64{0, (1<<32 - 1) * per, k.Sectors() - 144} {
			// Check every byte of the native sectors around each edit,
			// including single-sector, two-edge, and maximum-size writes.
			want := pattern(144*512, 55)
			if !k.Write(at, want[:65536]) || !k.Write(at+128, want[65536:]) {
				t.Fatal("seed")
			}
			for i := uint64(0); i < per; i++ {
				for _, n := range []int{1, 2, int(per) - 1, int(per) + 1, 128} {
					src := pattern(n*512, byte(i)^byte(n))
					saved := bytes.Clone(src)
					if !k.Write(at+i, src) || !bytes.Equal(src, saved) {
						t.Fatal("write", size, at, i, n)
					}
					copy(want[i*512:], saved)
					got := make([]byte, len(want))
					if !k.Read(at, got[:65536]) || !k.Read(at+128, got[65536:]) || !bytes.Equal(got, want) {
						t.Fatal("adjacent data changed", size, at, i, n)
					}
					clear(got)
					if !k.Read(at+i, got[:len(saved)]) || !bytes.Equal(got[:len(saved)], saved) {
						t.Fatal("misaligned read", size, at, i, n)
					}
				}
			}
		}
		h.commands = nil
		h.faults = []fault{{0x28, inData, "stall"}}
		if k.Write(1, make([]byte, 512)) || bytes.Contains(h.commands, []byte{0x2a}) {
			t.Fatal("partial write issued after failed read", h.commands)
		}
	}
}

func TestDiskProperties(t *testing.T) {
	h := newFakeDisk(1000)
	h.protected = true
	if _, k := started(t, h); !k.ReadOnly() || k.Write(0, make([]byte, 512)) || k.Flush() {
		t.Fatal("wrote to a disk that is protected")
	}
	// A stick that has no command for the flush has no cache.
	h = newFakeDisk(1000)
	h.noFlush = true
	if _, k := started(t, h); !k.Flush() || len(h.commands) != 0 {
		t.Fatalf("commands %x", h.commands)
	}
	for name, h := range map[string]*fakeDisk{
		"it has an unsupported sector size":                      {present: true, last: 1000, sector: 1536, config: diskConfig(0x50, 512)},
		"it does not tell its size":                              {present: true, last: ^uint64(0), sector: 4096, config: diskConfig(0x50, 512)},
		"it is something else than a disk":                       {present: true, last: 1000, sector: 512, kind: 5, config: diskConfig(0x50, 512)},
		"it only knows the protocol UAS, which is not supported": {present: true, config: diskConfig(0x62, 512)},
		"it does not answer":                                     {present: true, dead: true, config: diskConfig(0x50, 512)},
	} {
		_, k := plug(t, h)
		if k.Start() || k.Start() || k.Problem() != name || k.Gone() {
			t.Fatalf("problem %q instead of %q", k.Problem(), name)
		}
	}
}

func TestDiskStart(t *testing.T) {
	h := newFakeDisk(1000)
	h.notReady = 3
	h.sense = [3]byte{attention, 0x29, 0} // from its reset
	_, k := plug(t, h)
	for range 3 {
		if k.Start() || k.Problem() != "" || k.Gone() {
			t.Fatal("ready too early")
		}
	}
	if !k.Start() {
		t.Fatal("never ready")
	}
	// It goes to sleep, and wakes when it is used.
	h.faults = []fault{{0x28, inData, "stall"}}
	h.commands = nil
	got := make([]byte, 512)
	if k.Read(0, got) { // a hardware error, which nobody repeats
		t.Fatal("no error")
	}
	if !bytes.Equal(h.commands, []byte{0x28, 3}) || k.Gone() || !k.Read(0, got) {
		t.Fatalf("commands %x", h.commands)
	}
}

// Every fault that passes costs a retry and nothing else.
func TestDiskRecovery(t *testing.T) {
	for _, op := range []byte{0x28, 0x2a} {
		for _, f := range []struct {
			phase int
			kind  string
		}{
			{inCommand, "stall"}, {inCommand, "hang"},
			{inData, "hang"}, {inData, "short"},
			{inStatus, "stall"}, {inStatus, "hang"}, {inStatus, "empty"}, {inStatus, "short"},
			{inStatus, "tag"}, {inStatus, "signature"}, {inStatus, "phase"},
		} {
			for count := 1; count <= 3; count++ {
				h := newFakeDisk(1000)
				_, k := started(t, h)
				data := pattern(4096, 9)
				if !k.Write(8, data) {
					t.Fatal("no data")
				}
				h.waits = 0
				for range count {
					h.faults = append(h.faults, fault{op, f.phase, f.kind})
				}
				got, ok := bytes.Clone(data), false
				if op == 0x28 {
					clear(got)
					ok = k.Read(8, got) && bytes.Equal(got, data)
				} else {
					ok = k.Write(8, data)
				}
				name := fmt.Sprintf("%x: %d times %s in phase %d", op, count, f.kind, f.phase)
				// The status after a stall or nothing is asked for twice.
				again := f.phase == inStatus && (f.kind == "stall" || f.kind == "empty")
				if want := count < 3 || again; ok != want {
					t.Errorf("%s: %v", name, ok)
				}
				if k.Gone() || h.waits > count*31000 {
					t.Errorf("%s: gone %v after %d ms", name, k.Gone(), h.waits)
				}
				if h.faults = nil; !k.Read(8, got) || !bytes.Equal(got, data) || !k.Flush() {
					t.Errorf("%s: not usable any more", name)
				}
			}
		}
	}
}

// Without a disk a command ends soon, whatever it was doing.
func TestDiskUnplugged(t *testing.T) {
	for _, op := range []byte{0x28, 0x2a, 0x35} {
		for phase := inCommand; phase <= inStatus; phase++ {
			if op == 0x35 && phase == inData {
				continue
			}
			h := newFakeDisk(1000)
			b, k := started(t, h)
			h.faults = []fault{{op, phase, "unplug"}}
			buf, ok := make([]byte, 1024), true
			switch op {
			case 0x28:
				ok = k.Read(0, buf)
			case 0x2a:
				ok = k.Write(0, buf)
			case 0x35:
				ok = k.Flush()
			}
			if ok || !k.Gone() || h.waits > 1000 {
				t.Fatalf("%x in phase %d: %v after %d ms", op, phase, ok, h.waits)
			}
			if h.waits = 0; k.Read(0, buf) || k.Write(0, buf) || k.Flush() || h.waits != 0 {
				t.Fatal("still waits for a disk that is gone")
			}
			// The device stays for its user, also if the next one is there.
			h.present, h.changed, h.faults = true, true, nil
			b.CheckPorts(1000)
			if b.NextDisk() != nil || b.Count != 1 {
				t.Fatal("a second disk in the same place")
			}
			k.Close()
			b.CheckPorts(2000)
			d := b.NextDisk()
			if d == nil || b.Count != 1 {
				t.Fatal("the next disk is not there")
			}
			if k.Open(d); !k.Start() || !k.Write(0, buf) {
				t.Fatal("the next disk does not work")
			}
		}
	}
}

// Some devices only answer after another reset. One that never does is left
// alone until its port changes.
func TestSlowStart(t *testing.T) {
	h := newFakeDisk(1000)
	h.deaf = 2
	started(t, h)
	h = newFakeDisk(1000)
	h.deaf = 100
	b := new(Bus)
	b.Scan(h, 1)
	b.CheckPorts(1000)
	if h.plugged != 3 || b.Count != 1 || b.Errors != 1 || b.NextDisk() != nil {
		t.Fatalf("%d resets, %d devices, %d errors", h.plugged, b.Count, b.Errors)
	}
	h.changed, h.deaf = true, 0
	b.CheckPorts(2000)
	if b.NextDisk() == nil || b.Count != 1 {
		t.Fatal("no disk after it was plugged in again")
	}
}

func TestDiskFailure(t *testing.T) {
	// One that hangs whatever happens starts again as if plugged in.
	h := newFakeDisk(1000)
	b, k := started(t, h)
	h.dead = true
	if k.Read(0, make([]byte, 512)) || !k.Gone() || h.resets != 5 {
		t.Fatalf("gone %v after %d resets", k.Gone(), h.resets)
	}
	k.Close()
	h.dead = false
	b.CheckPorts(1000)
	if d := b.NextDisk(); d == nil {
		t.Fatal("no fresh start")
	} else if k.Open(d); !k.Start() {
		t.Fatal("no fresh start")
	}
	// Another card in a reader is another disk.
	h.faults = []fault{{0x28, inData, "stall"}}
	h.op = 0
	k.device.clear(&k.device.In)
	h.sense = [3]byte{attention, changed, 0}
	if k.command([16]byte{}, nil, false, 0) || !k.Gone() {
		t.Fatal("goes on with another card")
	}
	// Some always claim that bytes are missing.
	h = newFakeDisk(1000)
	h.faults = []fault{{0x12, inData, "miscount"}, {0x28, inData, "miscount"}}
	if _, k := started(t, h); !k.Read(0, make([]byte, 4096)) || len(h.commands) != 1 {
		t.Fatalf("commands %x", h.commands)
	}
}

func TestSuperSpeed(t *testing.T) {
	config := []byte{9, 2, 0, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 2, 8, 6, 0x50, 0,
		7, 5, 0x81, 2, 0, 4, 0, 6, 0x30, 15, 0, 0, 0, 7, 5, 2, 2, 0, 4, 0, 6, 0x30, 3, 0, 0, 0}
	config[2] = byte(len(config))
	d := Device{Speed: Super}
	if !d.selectConfig(config, &reportOptions{}) || d.kind != storage || d.In.Burst != 15 || d.Out.Burst != 3 || d.In.Packet != 1024 {
		t.Fatalf("wrong endpoints: %+v %+v", d.In, d.Out)
	}
	if d := (Device{Speed: High}); d.selectConfig(config, &reportOptions{}) {
		t.Fatal("packets of 1024 bytes at high speed")
	}
	// Bulk-only comes first even if the drive also has UAS.
	both := append(bytes.Clone(config), 9, 4, 0, 1, 4, 8, 6, 0x62, 0)
	both[2] = byte(len(both))
	if d := (Device{Speed: Super}); !d.selectConfig(both, &reportOptions{}) || d.Out.Packet == 0 || d.alt != 0 {
		t.Fatal("bulk-only transport is not used")
	}
}

// fakeHub is a hub of USB 3 with a disk at its second port.
type fakeHub struct {
	fakeDisk
	hub    *Device
	depth  int
	status [3]uint32
	log    []string
}

func (h *fakeHub) Connected(byte) (bool, bool) { return true, false }
func (h *fakeHub) Reset(byte) Speed            { return Super }

func (h *fakeHub) Control(d *Device, r Request, b []byte) int {
	if d.Parent != nil {
		if r.Type == 0x80 && r.Value == 0x100 {
			return copy(b, []byte{18, 1, 0, 3, 0, 0, 0, 9, 1, 2, 3, 4, 0, 1, 0, 0, 0, 1})
		}
		return h.fakeDisk.Control(d, r, b)
	}
	h.hub = d
	switch r {
	case Request{0x80, 6, 0x100, 0}:
		return copy(b, []byte{18, 1, 0, 3, 9, 0, 3, 9, 1, 2, 3, 4, 0, 1, 0, 0, 0, 1})
	case Request{0x80, 6, 0x200, 0}:
		return copy(b, []byte{9, 2, 31, 0, 1, 1, 0, 0xe0, 0, 9, 4, 0, 0, 1, 9, 0, 0, 0, 7, 5, 0x81, 3, 2, 0, 8, 6, 0x30, 0, 0, 2, 0})
	case Request{0, 9, 1, 0}:
		return 0
	case Request{0x20, 12, 0, 0}:
		h.depth++
		return 0
	case Request{0xa0, 6, 0x2a00, 0}:
		return copy(b, []byte{12, 0x2a, 2, 9, 0, 50, 0, 0, 0, 0, 0, 0})
	}
	port := r.Index
	if port < 1 || port > 2 {
		return Failed
	}
	s := &h.status[port]
	switch {
	case r.Type == 0xa3:
		binary.LittleEndian.PutUint32(b, *s)
		return 4
	case r.Type == 0x23 && r.Code == 3 && r.Value == 4: // reset
		*s = *s&^0x1e0 | 2 | 1<<20
	case r.Type == 0x23 && r.Code == 3 && r.Value == 28: // warm reset
		*s = *s&^0x1e0 | 3 | 1<<29 | 1<<16
	case r.Type == 0x23 && r.Code == 1 && r.Value >= 16:
		*s &^= 1 << r.Value
	}
	return 0
}

func TestSuperSpeedHub(t *testing.T) {
	h := &fakeHub{fakeDisk: *newFakeDisk(1000)}
	h.config = diskConfig(0x50, 1024)
	h.status[2] = 0x203 | 1<<16
	var b Bus
	b.Scan(h, 1)
	d := b.NextDisk()
	if d == nil || b.Errors != 0 || h.depth != 1 || d.Speed != Super || d.Port != 2 || d.Parent != h.hub {
		t.Fatalf("no disk behind the hub, %d errors", b.Errors)
	}
	if tt, _ := d.Translator(); tt != nil {
		t.Fatal("a split transaction at super speed")
	}
	if h.status[2]>>16 != 0 {
		t.Fatalf("changes %x stay", h.status[2])
	}
	var k Disk
	if k.Open(d); !k.Start() {
		t.Fatal(k.Problem())
	}
	// A link that failed takes the device with it, and a warm reset helps.
	h.status[2] = 0x201 | LinkInactive<<5
	b.CheckPorts(1000)
	if !k.Gone() || h.status[2]&2 == 0 {
		t.Fatal("the link stays inactive")
	}
	k.Close()
	b.CheckPorts(2000)
	b.CheckPorts(3000)
	if d = b.NextDisk(); d == nil || b.Count != 2 {
		t.Fatal("the disk does not come back")
	}
	// The hub goes, and all behind it.
	k.Open(d)
	h.hub.Gone = true
	b.CheckPorts(4000)
	if !k.Gone() || b.Count != 2 {
		t.Fatal("the disk survives its hub")
	}
	k.Close()
	h.hub.Gone = true
	b.CheckPorts(5000)
	if b.Count != 2 || b.NextDisk() == nil {
		t.Fatalf("%d devices", b.Count)
	}
}

func TestFlushFailureIsNotAnUncachedDisk(t *testing.T) {
	for _, descriptor := range []bool{false, true} {
		for _, cached := range []bool{false, true} {
			h := newFakeDisk(1000)
			h.descriptor, h.writeBack, h.noFlush, h.flushError = descriptor, cached, true, !cached
			_, k := started(t, h)
			if !k.ReadOnly() || k.Flush() || k.Write(3, make([]byte, 512)) || !k.Read(3, make([]byte, 512)) {
				t.Fatalf("unsafe mount with cached=%v descriptor=%v", cached, descriptor)
			}
		}
		h := newFakeDisk(1000)
		h.descriptor, h.writeBack = descriptor, true
		_, k := started(t, h)
		if k.ReadOnly() || !k.Flush() {
			t.Fatal("rejected a working disk")
		}
		h.flushError = true
		if k.Flush() || k.Flush() {
			t.Fatal("ignored a late flush error")
		}
	}
}
