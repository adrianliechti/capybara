// Package media reads and writes ordinary files on removable media. The
// kernel serializes operations on a mount. All its working space belongs to
// the mount, including the pages held back until an edit has succeeded.
package media

import (
	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
)

const (
	sector   = block.SectorSize
	pageSize = 4096
)

const (
	// Save the data before publishing the names that lead to it. A sector
	// touched more than once gets the last of the applicable phases.
	payload = 1 + iota
	allocation
	record
	directory
	release
)

type page struct {
	at                uint64 // byte offset + 1, zero if unused
	dirty             [pageSize / sector]byte
	pinned, recent    bool
	verified          bool  // Fletcher checksum matched this exact APFS page
	slot, valid, next uint8 // cache slot and sectors present
	revision          uint64
	data              [pageSize]byte
}

func u16(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }
func u32(b []byte) uint32 {
	_ = b[3]
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}
func u64(b []byte) uint64      { return uint64(u32(b)) | uint64(u32(b[4:]))<<32 }
func put16(b []byte, n uint16) { b[0], b[1] = byte(n), byte(n>>8) }
func put32(b []byte, n uint32) {
	_ = b[3]
	b[0], b[1], b[2], b[3] = byte(n), byte(n>>8), byte(n>>16), byte(n>>24)
}
func put64(b []byte, n uint64) { put32(b, uint32(n)); put32(b[4:], uint32(n>>32)) }
func ceil(n, by uint64) uint64 {
	if n == 0 {
		return 0
	}
	return 1 + (n-1)/by
}

func (v *Volume) fail(err fs.Result) {
	if v.err == fs.OK {
		v.err = err
	}
}

// All offsets, including those for the dirty flag and the last partial
// page, are relative to this partition. Never let a bad length or a wrapped
// offset reach a neighbouring partition.
func (v *Volume) valid(at uint64, n int) bool {
	if v.err != fs.OK {
		return false
	}
	if at > v.bytes || uint64(n) > v.bytes-at {
		v.fail(fs.Corrupt)
		return false
	}
	return true
}

func (v *Volume) raw(at uint64, buf []byte, write bool) bool {
	if !v.valid(at, len(buf)) {
		return false
	}
	if at%sector != 0 || !block.Valid(v.part.Sectors, at/sector, len(buf)) {
		v.fail(fs.Corrupt)
		return false
	}
	lba := v.part.First + at/sector
	var start uint64
	if v.clock != nil {
		start = v.clock()
	}
	ok := false
	if write {
		ok = !v.readOnly && v.disk.Write(lba, buf)
	} else {
		ok = v.disk.Read(lba, buf)
	}
	if v.clock != nil {
		ticks := v.clock() - start
		if write {
			v.traffic.Writes++
			v.traffic.WriteTicks += ticks
		} else {
			v.traffic.Reads++
			v.traffic.ReadTicks += ticks
		}
	}
	if !ok {
		v.fail(fs.IOError)
	}
	return ok
}

// Zero ends a bucket chain, other values are cache slot + 1. A miss
// need only search this bucket, including after the clock wraps.
func (v *Volume) bucket(base uint64) *uint8 {
	key := base / pageSize
	return &v.buckets[(key^(key>>9))%uint64(len(v.buckets))]
}

func (v *Volume) cached(base uint64) *page {
	for i := *v.bucket(base); i != 0; {
		p := &v.pages[i-1]
		if p.at == base+1 {
			return p
		}
		i = p.next
	}
	return nil
}

func (v *Volume) evict(p *page) {
	if p.at != 0 {
		link := v.bucket(p.at - 1)
		for *link != p.slot+1 {
			link = &v.pages[*link-1].next
		}
		*link = p.next
		p.at = 0
	}
}

func (v *Volume) revised(p *page) {
	v.revision++
	p.revision, p.verified = v.revision, false
}

func (v *Volume) get(at uint64) *page { return v.fetch(at, false) }

func (v *Volume) fetch(at uint64, overwrite bool) *page {
	base := at &^ (pageSize - 1)
	if p := v.cached(base); p != nil {
		p.recent = true
		// An aligned overwrite only needs its own sectors. A later
		// read of a partial page must also see the untouched sectors.
		if !overwrite && p.valid != 0xff {
			end := int(min(pageSize, v.bytes-base) / sector)
			for i := 0; i < end; {
				if p.valid&(1<<uint(i)) != 0 {
					i++
					continue
				}
				first := i
				for i < end && p.valid&(1<<uint(i)) == 0 {
					i++
				}
				if !v.raw(base+uint64(first)*sector, p.data[first*sector:i*sector], false) {
					return nil
				}
			}
			p.valid = 0xff
		}
		return p
	}
	// Pinned pages must stay until commit. A full cache fails the entire
	// operation before the first write instead of doing partial writeback.
	// Give frequently visited metadata one extra pass of the clock.
	for range 2 * len(v.pages) {
		i := v.hand
		v.hand = (v.hand + 1) % len(v.pages)
		p := &v.pages[i]
		if p.pinned {
			continue
		}
		if p.recent {
			p.recent = false
			continue
		}
		v.evict(p)
		p.slot, p.valid = uint8(i), 0
		v.revised(p)
		if !overwrite {
			if !v.raw(base, p.data[:min(pageSize, v.bytes-base)], false) {
				return nil
			}
			p.valid = 0xff
		}
		bucket := v.bucket(base)
		p.at, p.next, *bucket = base+1, *bucket, p.slot+1
		return p
	}
	v.fail(fs.TooLarge)
	return nil
}

func (v *Volume) read(at uint64, dst []byte) bool {
	if !v.valid(at, len(dst)) {
		return false
	}
	for len(dst) > 0 {
		// Stream long, aligned runs with one SCSI request. Once an edit
		// has pinned a page, reads must see its unpublished contents.
		if !v.changed && at%sector == 0 && (len(dst) >= 2*pageSize || len(dst) >= pageSize && at%pageSize != 0) {
			n := min(len(dst)&^(sector-1), len(v.bulk))
			if !v.raw(at, v.bulk[:n], false) {
				return false
			}
			copy(dst, v.bulk[:n])
			dst, at = dst[n:], at+uint64(n)
			continue
		}
		p := v.get(at)
		if p == nil {
			return false
		}
		n := copy(dst, p.data[at%pageSize:])
		dst, at = dst[n:], at+uint64(n)
	}
	return true
}

func (v *Volume) stage(at uint64, src []byte, phase byte) {
	if v.readOnly {
		v.fail(fs.ReadOnly)
		return
	}
	if !v.valid(at, len(src)) {
		return
	}
	for len(src) > 0 {
		first := int(at % pageSize)
		p := v.fetch(at, first%sector == 0 && min(len(src), pageSize-first)%sector == 0)
		if p == nil {
			return
		}
		n := copy(p.data[first:], src)
		v.revised(p)
		if n == pageSize && !p.pinned {
			p.all(phase)
		} else {
			for i := first / sector; i <= (first+n-1)/sector; i++ {
				p.dirty[i] = max(p.dirty[i], phase)
				p.valid |= 1 << uint(i)
			}
		}
		v.pinPage(p)
		src, at = src[n:], at+uint64(n)
	}
}

func (p *page) all(phase byte) {
	p.valid = 0xff
	p.dirty = [8]byte{phase, phase, phase, phase, phase, phase, phase, phase}
}

func (v *Volume) pinPage(p *page) {
	if !p.pinned {
		// Maintain physical order to coalesce even after cache wrap.
		i := v.npending
		for i > 0 && v.pages[v.pending[i-1]].at > p.at {
			v.pending[i] = v.pending[i-1]
			i--
		}
		v.pending[i] = p.slot
		v.npending++
		p.pinned, v.changed = true, true
	}
}

func (v *Volume) zero(at, n uint64, phase byte) {
	for n != 0 && v.err == fs.OK {
		s := min(n, pageSize-at%pageSize)
		v.stage(at, v.zeros[:s], phase)
		at, n = at+s, n-s
	}
}

func (v *Volume) invalidate() {
	clear(v.buckets[:])
	clear(v.ap.locations[:])
	v.ap.edit.checkedRevision = 0
	// A stream cursor and its validated allocation may depend on FAT
	// or bitmap sectors that the next read must fetch again.
	v.ex.last, v.ex.checked, v.ex.updated = exStream{}, exStream{}, exStream{}
	v.ex.cursor = exCursor{}
	v.markerValid, v.nt.masterValid, v.nt.protected = false, false, false
	for i := range v.pages {
		p := &v.pages[i]
		p.at, p.pinned, p.recent = 0, false, false
		clear(p.dirty[:])
	}
	v.changed, v.npending = false, 0
}

func (v *Volume) flush() {
	if v.err != fs.OK {
		return
	}
	var start uint64
	if v.clock != nil {
		start = v.clock()
	}
	if !v.disk.Flush() {
		v.fail(fs.IOError)
	}
	if v.clock != nil {
		v.traffic.Flushes++
		v.traffic.FlushTicks += v.clock() - start
	}
}

// A change is planned against cached pages. Only a successful plan can
// dirty the medium. Marking it dirty first is important: we do not replay a
// Linux or Windows journal. A drive unplugged during a commit must go back
// to its native tools for checking before we allow another write.
func (v *Volume) commit() {
	if v.ap.edit.active {
		v.apFlush()
		return
	}
	cow := v.part.System == "APFS"
	if !cow {
		v.mark(true)
		v.flush()
	}
	for phase := byte(payload); phase <= release && v.err == fs.OK; phase++ {
		written := false
		for index, slot := range v.pending[:v.npending] {
			p := &v.pages[slot]
			for j := 0; j < len(p.dirty); {
				if p.dirty[j] != phase {
					j++
					continue
				}
				start := j
				for j < len(p.dirty) && p.dirty[j] == phase {
					j++
				}
				at := p.at - 1 + uint64(start)*sector
				b := p.data[start*sector : j*sector]
				// Join successive pages only inside the same ordering
				// phase. Never write a clean neighbouring sector.
				if j == len(p.dirty) {
					for _, next := range v.pending[index+1 : v.npending] {
						q := &v.pages[next]
						if q.at-1 != at+uint64(len(b)) {
							break
						}
						// A run may end in the middle of the next page,
						// e.g. a 4 KiB write on a 1 KiB ext4 filesystem.
						k := 0
						for k < len(q.dirty) && q.dirty[k] == phase && len(b)+(k+1)*sector <= len(v.bulk) {
							k++
						}
						if k == 0 {
							break
						}
						if len(b) <= pageSize {
							copy(v.bulk[:], b)
						}
						n := len(b)
						b = v.bulk[:n+k*sector]
						copy(b[n:], q.data[:k*sector])
						clear(q.dirty[:k])
						if k < len(q.dirty) {
							break
						}
					}
				}
				if !v.raw(at, b, true) {
					return
				}
				clear(p.dirty[start:j])
				written = true
			}
		}
		// A USB bridge can acknowledge and reorder writes in its cache.
		// Make each nonempty phase durable before publishing its references.
		if written {
			v.flush()
		}
	}
	if !cow && v.err == fs.OK {
		v.mark(false)
		v.flush()
	}
}

// Raw writes to dirty markers bypass the page cache. After both
// barriers, keep the clean copy coherent even where it shares a page
// with an inode table, group descriptor or other MFT records.
func (v *Volume) syncMarker(at uint64, n int) {
	b := v.marker[:n]
	for len(b) > 0 {
		off := at % pageSize
		s := min(len(b), pageSize-int(off))
		if p := v.cached(at - off); p != nil {
			copy(p.data[off:], b[:s])
			v.revised(p)
		}
		b, at = b[s:], at+uint64(s)
	}
}

func (v *Volume) committed() {
	for _, slot := range v.pending[:v.npending] {
		p := &v.pages[slot]
		p.pinned = false
		clear(p.dirty[:])
	}
	switch v.part.System {
	case "exFAT":
		v.syncMarker(0, sector)
	case "ext4":
		v.syncMarker(1024, 1024)
	case "NTFS":
		v.syncMarker(v.nt.volume, v.nt.recordSize)
		v.syncMarker(v.nt.mirror+3*uint64(v.nt.recordSize), v.nt.recordSize)
	}
	v.changed, v.npending = false, 0
}

func (v *Volume) mark(dirty bool) {
	switch v.part.System {
	case "exFAT":
		v.exMark(dirty)
	case "ext4":
		v.extMark(dirty)
	case "NTFS":
		v.ntMark(dirty)
	}
	v.markerValid = v.err == fs.OK
}

func (v *Volume) finish(r fs.Result) fs.Result {
	if v.changed || v.ap.edit.active {
		v.changes++ // invalidate remote attributes, including directory listings
	}
	if v.ap.edit.active && r == fs.OK && v.err == fs.OK {
		r = v.apPublish()
	}
	if v.changed && r == fs.OK && v.err == fs.OK {
		v.commit()
	}
	if v.err != fs.OK {
		r = v.err
	}
	if v.ap.edit.active {
		if r == fs.OK {
			v.apCommitted()
			if v.ap.edit.reclaim {
				r = v.apReclaim()
			}
		}
		v.ap.edit.active = false
		if v.err != fs.OK {
			r = v.err
		}
	}
	if r == fs.OK && v.ex.rootSize != 0 {
		v.root.size = v.ex.rootSize
		v.ex.tail = v.ex.newTail
	}
	v.ex.rootSize, v.ex.newTail = 0, 0
	if r == fs.IOError || r == fs.Corrupt || r == fs.BadData {
		v.readOnly, v.damaged = true, true
	}
	if v.changed {
		// A payload-only edit can reuse the same chain. exLink resets
		// the cursor on FAT changes, and all other edits expire it.
		if v.ex.last != v.ex.updated {
			v.ex.last = exStream{}
		}
		v.ex.checked, v.ex.updated = v.ex.updated, exStream{}
	}
	if r != fs.OK {
		v.ex.checked = exStream{}
	}
	if v.changed && r == fs.OK {
		v.committed()
	} else if v.changed || r == fs.IOError || r == fs.Corrupt || r == fs.BadData {
		v.invalidate()
	}
	v.err = fs.OK
	return r
}
