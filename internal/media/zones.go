package media

import "github.com/adrianliechti/capybara/internal/fs"

// Protect filesystem metadata even when the bitmap or an extent claims a
// metadata block belongs to an ordinary file. Store coalesced half-open
// ranges, since flex_bg packs many groups' bitmaps and tables together.
type zone struct{ first, end uint64 }
type zones struct {
	spans [8192]zone
	n     int
}

func (z *zones) at(first uint64) int {
	lo, hi := 0, z.n
	for lo < hi {
		mid := (lo + hi) / 2
		if z.spans[mid].end <= first {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

func (z *zones) overlaps(first, n uint64) bool {
	i := z.at(first)
	return first+n < first || i < z.n && z.spans[i].first < first+n
}

func (z *zones) add(first, n uint64) fs.Result {
	end := first + n
	i := z.at(first)
	if end <= first || i < z.n && z.spans[i].first < end {
		return fs.Corrupt
	}
	left := i > 0 && z.spans[i-1].end == first
	right := i < z.n && z.spans[i].first == end
	switch {
	case left && right:
		z.spans[i-1].end = z.spans[i].end
		copy(z.spans[i:z.n-1], z.spans[i+1:z.n])
		z.n--
	case left:
		z.spans[i-1].end = end
	case right:
		z.spans[i].first = first
	case z.n == len(z.spans):
		return fs.Unsupported
	default:
		copy(z.spans[i+1:z.n+1], z.spans[i:z.n])
		z.spans[i] = zone{first, end}
		z.n++
	}
	return fs.OK
}

// remove releases a previously reserved, contiguous range. Refuse a
// partial match, including any hole between two reservations.
func (z *zones) remove(first, n uint64) fs.Result {
	end := first + n
	i := z.at(first)
	if end <= first || i == z.n || first < z.spans[i].first || end > z.spans[i].end {
		return fs.Corrupt
	}
	s := z.spans[i]
	switch {
	case first == s.first && end == s.end:
		copy(z.spans[i:z.n-1], z.spans[i+1:z.n])
		z.n--
	case first == s.first:
		z.spans[i].first = end
	case end == s.end:
		z.spans[i].end = first
	case z.n == len(z.spans):
		return fs.Unsupported
	default:
		copy(z.spans[i+2:z.n+1], z.spans[i+1:z.n])
		z.spans[i].end = first
		z.spans[i+1] = zone{end, s.end}
		z.n++
	}
	return fs.OK
}
