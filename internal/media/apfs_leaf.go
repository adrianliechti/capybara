package media

import "github.com/adrianliechti/capybara/internal/fs"

type apPlan struct {
	split           [apMapLimit + 1]int
	keep            [apMapLimit]apMapping
	n, longK, longV int
}

func (p *apPlan) add(end int, m apMapping) bool {
	if p.n >= apMapLimit-1 || end <= p.split[p.n] {
		return false
	}
	p.keep[p.n] = m
	p.n++
	p.split[p.n] = end
	return true
}

func (e *apEdit) fits(sub uint32, first, end int) bool {
	size := apTable(end - first)
	if sub == apRefs {
		size += 28 * (end - first)
	} else {
		for _, s := range e.files.slots[first:end] {
			size += int(s.key) + int(s.val)
		}
	}
	return size <= pageSize-96
}

// Keep the old leaf boundaries when updating an existing run. One
// replacement can add at most two keys. Split a full leaf locally so
// an insertion near the start does not shift every following leaf.
func (v *Volume) apReuseLeaves(sub uint32, count int, old []uint64, l *apLayout, p *apPlan) bool {
	e := &v.ap.edit
	if !e.replaced || l.n == 0 || l.n != len(old) || int(l.end[l.n-1]) != count {
		return false
	}
	p.longK, p.longV = l.longK, l.longV
	for i, at := range old {
		first, end := p.split[p.n], int(l.end[i])
		if end == first {
			continue
		}
		if end < first || end > count {
			return false
		}
		var m apMapping
		if !l.dirty[i] {
			if page := v.cached(at * pageSize); page != nil && page.verified {
				b := page.data[:]
				if u32(b[28:]) != sub || int(u32(b[36:])) != end-first {
					return false
				}
				m = apMapping{u64(b[8:]), u64(b[16:]), at}
			}
		}
		if m.at == 0 && !e.fits(sub, first, end) {
			mid := (first + end) / 2
			if !e.fits(sub, first, mid) || !e.fits(sub, mid, end) || !p.add(mid, apMapping{}) {
				return false
			}
		}
		if !p.add(end, m) {
			return false
		}
	}
	return p.n >= 2
}

// A shared leaf remains reachable from both checkpoints. Cancel its
// planned retirement, and count only replaced metadata when accounting
// for data block frees. Its bitmap reservation never changed.
func (e *apEdit) retain(at uint64) fs.Result {
	if e.reserve == 0 || e.nmeta == len(e.metadata) {
		return fs.Corrupt
	}
	for i, z := range e.retired[:e.nretired] {
		if z.first == at && z.end == at+1 {
			copy(e.retired[i:], e.retired[i+1:e.nretired])
			e.nretired--
			e.reserve--
			e.metadata[e.nmeta] = at
			e.nmeta++
			return fs.OK
		}
	}
	return fs.Corrupt
}

// Reused virtual nodes keep their original object and transaction IDs.
// The object map must be ordered by ID even after a leaf splits.
func (e *apEdit) mapNode(m apMapping) fs.Result {
	if e.used == len(e.objects) {
		return fs.TooLarge
	}
	i := e.used
	for i > 0 && e.objects[i-1].oid > m.oid {
		i--
	}
	if i > 0 && e.objects[i-1].oid == m.oid {
		return fs.Corrupt
	}
	copy(e.objects[i+1:e.used+1], e.objects[i:e.used])
	e.objects[i] = m
	e.used++
	return fs.OK
}

func (e *apEdit) packLeaves(sub uint32, count int, p *apPlan) fs.Result {
	*p = apPlan{}
	size := 0
	for i := 0; i < count; i++ {
		key, val := 8, 20
		if sub == apFiles {
			slot := e.files.slots[i]
			key, val = int(slot.key), int(slot.val)
		}
		p.longK, p.longV = max(p.longK, key), max(p.longV, val)
		if size+key+val+apTable(i-p.split[p.n]+1) > pageSize-96 {
			if !p.add(i, apMapping{}) {
				return fs.TooLarge
			}
			size = 0
		}
		size += key + val
	}
	if p.n != 0 && !p.add(count, apMapping{}) {
		return fs.TooLarge
	}
	return fs.OK
}
