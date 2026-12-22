package fs

import "github.com/adrianliechti/capybara/internal/block"

type Result uint8

const (
	OK Result = iota
	NoVolume
	TooSmall
	Corrupt
	IOError
	ReadOnly
	BadName
	NotFound
	Exists
	Full
	TooLarge
	BadData
)

func (e Result) String() string {
	switch e {
	case OK:
		return "ok"
	case NoVolume:
		return "no filesystem mounted"
	case TooSmall:
		return "disk too small for WFS1"
	case Corrupt:
		return "no valid WFS1 directory"
	case IOError:
		return "disk I/O failed"
	case ReadOnly:
		return "filesystem is read-only"
	case BadName:
		return "invalid filename"
	case NotFound:
		return "file not found"
	case Exists:
		return "destination already exists"
	case Full:
		return "directory full"
	case TooLarge:
		return "file exceeds 65536 bytes"
	case BadData:
		return "file checksum mismatch"
	}
	return "unknown filesystem error"
}

// A Volume owns all its scratch space. Operations are synchronous and
// serialized by the caller. No heap is needed by the kernel.
type Volume struct {
	dev      block.Device
	pages    [2]page
	active   int
	readOnly bool
	data     [MaxSize]byte
	staging  [MaxSize]byte
}

// Format initializes a new image on the host.
func Format(d block.Device) Result {
	return format(d, new(page))
}

// Format initializes an empty device using the volume's own scratch space.
// The bare-metal RAM disk has no heap. Mount the device before using it.
func (v *Volume) Format(d block.Device) Result {
	v.dev = nil
	return format(d, &v.pages[0])
}

func format(d block.Device, p *page) Result {
	if d.Sectors() < Sectors {
		return TooSmall
	}
	if d.ReadOnly() {
		return ReadOnly
	}
	clear(p[:])
	for i := 0; i < 2; i++ {
		p.seal(uint64(i))
		if !d.Write(uint64(i*pageSectors), p[:]) || !d.Flush() {
			return IOError
		}
	}
	return OK
}

func (v *Volume) Mount(d block.Device) Result {
	v.dev = nil
	if d.Sectors() < Sectors {
		return TooSmall
	}
	for i := range v.pages {
		if !d.Read(uint64(i*pageSectors), v.pages[i][:]) {
			return IOError
		}
	}
	a, b := &v.pages[0], &v.pages[1]
	goodA, goodB := a.valid(), b.valid()
	if !goodA && !goodB {
		return Corrupt
	}
	v.active = 0
	if !goodA || (goodB && int64(b.generation()-a.generation()) > 0) {
		v.active = 1
	}
	v.dev, v.readOnly = d, d.ReadOnly()
	return OK
}

func (v *Volume) Mounted() bool  { return v.dev != nil }
func (v *Volume) ReadOnly() bool { return v.readOnly }

// Entry returns a borrowed filename, valid until the next mutation.
// An unused slot has a nil name.
func (v *Volume) Entry(i int) ([]byte, int) {
	if !v.Mounted() || i < 0 || i >= MaxFiles {
		return nil, 0
	}
	r := v.pages[v.active].entry(i)
	if r[0] == 0 {
		return nil, 0
	}
	return r.name(), r.size()
}

func (v *Volume) lookup(name []byte) (int, Result) {
	if !v.Mounted() {
		return -1, NoVolume
	}
	if !validName(name) {
		return -1, BadName
	}
	i := v.pages[v.active].find(name)
	if i < 0 {
		return -1, NotFound
	}
	return i, OK
}

func round(n int) int { return (n + block.SectorSize - 1) &^ (block.SectorSize - 1) }

// Read returns borrowed data, valid until the next Read. It can be
// passed directly to Write, including an append to another file.
func (v *Volume) Read(name []byte) ([]byte, Result) {
	i, err := v.lookup(name)
	if err != OK {
		return nil, err
	}
	r := v.pages[v.active].entry(i)
	if err := v.load(r, v.data[:]); err != OK {
		return nil, err
	}
	return v.data[:r.size()], OK
}

func (v *Volume) load(r record, buf []byte) Result {
	n := r.size()
	if n != 0 && !v.dev.Read(r.sector(), buf[:round(n)]) {
		return IOError
	}
	if checksum(buf[:n]) != u32(r[8:]) {
		return BadData
	}
	return OK
}

// edit copies the current snapshot before changing just one record.
func (v *Volume) edit(index int) record {
	next := &v.pages[1-v.active]
	*next = v.pages[v.active]
	return next.entry(index)
}

func (v *Volume) commit() Result {
	next := 1 - v.active
	p := &v.pages[next]
	p.seal(v.pages[v.active].generation() + 1)
	if !v.dev.Write(uint64(next*pageSectors), p[:]) || !v.dev.Flush() {
		// A failed flush may still have published the new directory.
		// Never recycle an extent until a remount resolves the outcome.
		v.readOnly = true
		return IOError
	}
	v.active = next
	return OK
}

// Write creates or replaces a file, or extends its contents when appendTo
// is true. A fresh extent is durable before any directory points at it.
func (v *Volume) Write(name, src []byte, appendTo bool) Result {
	i, err := v.lookup(name)
	if err != OK && err != NotFound {
		return err
	}
	if v.readOnly {
		return ReadOnly
	}
	p := &v.pages[v.active]
	n := 0
	if i < 0 {
		i = p.find(nil)
		if i < 0 {
			return Full
		}
	} else if appendTo {
		n = p.entry(i).size()
	}
	if len(src) > MaxSize-n {
		return TooLarge
	}
	if n != 0 {
		if err := v.load(p.entry(i), v.staging[:]); err != OK {
			return err
		}
	}
	n += copy(v.staging[n:], src)
	clear(v.staging[n:round(n)])
	r := v.edit(i)
	r.setName(name)
	r[1] = p.freeExtent()
	put32(r[4:], uint32(n))
	put32(r[8:], checksum(v.staging[:n]))
	if n > 0 && (!v.dev.Write(r.sector(), v.staging[:round(n)]) || !v.dev.Flush()) {
		v.readOnly = true
		return IOError
	}
	return v.commit()
}

func (v *Volume) Touch(name []byte) Result {
	_, err := v.lookup(name)
	if err == NotFound {
		return v.Write(name, nil, false)
	}
	return err
}

func (v *Volume) Remove(name []byte) Result {
	i, err := v.lookup(name)
	if err != OK {
		return err
	}
	if v.readOnly {
		return ReadOnly
	}
	clear(v.edit(i))
	return v.commit()
}

func (v *Volume) Rename(old, name []byte) Result {
	i, err := v.lookup(old)
	if err != OK {
		return err
	}
	if v.readOnly {
		return ReadOnly
	}
	if !validName(name) {
		return BadName
	}
	if v.pages[v.active].find(name) >= 0 {
		return Exists
	}
	v.edit(i).setName(name)
	return v.commit()
}
