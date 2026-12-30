package fs

// RecordLock covers [Start, End). The caller chooses the identity of the
// file and owner, and serializes access. Locks are never written to disk.
type RecordLock struct {
	File, Owner int
	Start, End  uint64
	Write       bool
}

// Build the replacement in a spare table so splitting an existing lock
// at capacity leaves every prior lock intact. The kernel has no heap.
type FileLocks struct {
	tables [2]lockList
	active int
}

type lockList struct {
	entries [256]RecordLock
	n       int
}

func (l *lockList) add(r RecordLock) {
	if l.n < len(l.entries) {
		l.entries[l.n] = r
	}
	l.n++
}

func (s *FileLocks) Conflict(r RecordLock) (RecordLock, bool) {
	l := &s.tables[s.active]
	for _, other := range l.entries[:l.n] {
		if r.File == other.File && r.Owner != other.Owner && (r.Write || other.Write) &&
			r.Start < other.End && other.Start < r.End {
			return other, true
		}
	}
	return RecordLock{}, false
}

// Change replaces this owner's locks in a range. Adjacent locks of
// the same type coalesce even if acquired in separate operations.
func (s *FileLocks) Change(r RecordLock, unlock bool) Result {
	if r.End <= r.Start {
		return BadData
	}
	if !unlock {
		if _, conflict := s.Conflict(r); conflict {
			return Busy
		}
	}
	cur, next := &s.tables[s.active], &s.tables[1-s.active]
	next.n = 0
	for _, old := range cur.entries[:cur.n] {
		switch {
		case old.File != r.File || old.Owner != r.Owner || old.End < r.Start || old.Start > r.End:
			next.add(old)
		case !unlock && old.Write == r.Write:
			r.Start, r.End = min(old.Start, r.Start), max(old.End, r.End)
		default:
			// Keep the parts on either side of the replaced range.
			if old.Start < r.Start {
				left := old
				left.End = r.Start
				next.add(left)
			}
			if old.End > r.End {
				old.Start = r.End
				next.add(old)
			}
		}
	}
	if !unlock {
		next.add(r)
	}
	if next.n > len(next.entries) {
		return Full
	}
	s.active = 1 - s.active
	return OK
}

func (s *FileLocks) Release(file, owner int) {
	l := &s.tables[s.active]
	for i := l.n - 1; i >= 0; i-- {
		if r := l.entries[i]; r.File == file && r.Owner == owner {
			l.n--
			l.entries[i] = l.entries[l.n]
		}
	}
}

// Held reports whether an owner still has any part of a file locked.
func (s *FileLocks) Held(file, owner int) bool {
	l := &s.tables[s.active]
	for _, r := range l.entries[:l.n] {
		if r.File == file && r.Owner == owner {
			return true
		}
	}
	return false
}
