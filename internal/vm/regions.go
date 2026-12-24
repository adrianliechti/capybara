// Package vm tracks the mappings of one 64-bit user process. Physical
// memory and page tables are supplied by the kernel on first access.
package vm

const (
	Page  = 4096
	Read  = 1
	Write = 2
	Exec  = 4
	// Low addresses are reserved for the executable, MMIO and kernel.
	Base  = 1 << 32
	Limit = 1 << 47
)

type region struct {
	start, end, prot uint64
}

// Space contains sorted, disjoint, page-aligned regions. Below Base only
// validated ELF protection changes are allowed. A reservation with zero
// protection still occupies virtual address space.
type Space struct {
	regions [1024]region
	count   int
}

func (s *Space) Reset() { s.count = 0 }

// Length returns zero for invalid or overflowing requests.
func Length(n uint64) uint64 {
	if n > Limit-Base {
		return 0
	}
	return (n + Page - 1) &^ (Page - 1)
}

func Valid(start, size uint64) bool {
	return start >= Base && start%Page == 0 && size > 0 && size%Page == 0 &&
		start < Limit && size <= Limit-start
}

func (s *Space) first(addr uint64) int {
	lo, hi := 0, s.count
	for lo < hi {
		mid := (lo + hi) / 2
		if s.regions[mid].end <= addr {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func (s *Space) Protection(addr uint64) uint64 {
	return s.protection(addr, 0)
}

func (s *Space) protection(addr, fallback uint64) uint64 {
	i := s.first(addr)
	if i < s.count && s.regions[i].start <= addr {
		return s.regions[i].prot
	}
	return fallback
}

// Uniform reports whether one region, with one protection, holds the range.
func (s *Space) Uniform(start, size uint64) bool {
	i := s.first(start)
	return i < s.count && s.regions[i].start <= start && size <= s.regions[i].end-start
}

// Gap honors a free hint, otherwise uses first fit.
func (s *Space) Gap(hint, size uint64) uint64 {
	if Valid(hint, size) {
		if i := s.first(hint); i == s.count || s.regions[i].start >= hint+size {
			return hint
		}
	}
	at := uint64(Base)
	for _, r := range s.regions[s.first(Base):s.count] {
		if r.start-at >= size {
			break
		}
		at = r.end
	}
	if !Valid(at, size) {
		return 0
	}
	return at
}

func (s *Space) Covers(start, size uint64) bool {
	if !Valid(start, size) {
		return false
	}
	at := start
	for i := s.first(start); i < s.count; i++ {
		r := s.regions[i]
		if r.start > at {
			break
		}
		at = r.end
		if at >= start+size {
			return true
		}
	}
	return false
}

// Set replaces (or removes) an interval. Compute both boundary fragments
// and check capacity before changing any state. Merge compatible neighbors.
func (s *Space) Set(start, size, prot uint64, remove bool) bool {
	if !Valid(start, size) || prot > 7 {
		return false
	}
	return s.set(start, size, prot, remove)
}

func (s *Space) set(start, size, prot uint64, remove bool) bool {
	end := start + size
	i, j := s.first(start), s.first(end-1)
	if j < s.count && s.regions[j].start < end {
		j++
	}
	var changed [3]region
	n := 0
	if i < s.count && s.regions[i].start < start {
		changed[n] = region{s.regions[i].start, start, s.regions[i].prot}
		n++
	}
	if !remove {
		changed[n] = region{start, end, prot}
		n++
	}
	if j > 0 && s.regions[j-1].end > end {
		changed[n] = region{end, s.regions[j-1].end, s.regions[j-1].prot}
		n++
	}
	newCount := s.count - (j - i) + n
	if newCount > len(s.regions) {
		return false
	}
	copy(s.regions[i+n:newCount], s.regions[j:s.count])
	copy(s.regions[i:], changed[:n])
	s.count = 0
	for _, r := range s.regions[:newCount] {
		if s.count > 0 {
			last := &s.regions[s.count-1]
			if last.end == r.start && last.prot == r.prot {
				last.end = r.end
				continue
			}
		}
		s.regions[s.count] = r
		s.count++
	}
	return true
}
