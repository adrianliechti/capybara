package block

// A Mover is a driver that transfers sectors, counted from the start of the
// disk. They are there, and nobody writes to a disk that is read-only.
type Mover interface {
	Move(sector uint64, data []byte, write bool) bool
}

// Span is the part of a disk that is in use, which can be behind boot files. A
// driver embeds it and gets all of Device but Flush.
type Span struct {
	mover        Mover
	first, total uint64
	readOnly     bool
	limit        int
}

// Init takes the size of the whole disk, and uses all of it.
func (s *Span) Init(m Mover, sectors uint64, readOnly bool) {
	*s = Span{mover: m, total: sectors, readOnly: readOnly, limit: MaxTransfer}
}

// SetLimit applies the driver's maximum length to each hardware
// request. A device can require a smaller transfer than the ordinary
// buffer. Only drivers with space for a batch should raise the limit.
func (s *Span) SetLimit(bytes uint32) bool {
	if bytes < SectorSize {
		return false
	}
	s.limit = int(min(bytes, MaxBatch)) / SectorSize * SectorSize
	return true
}

// Narrow leaves out what is before a sector.
func (s *Span) Narrow(first uint64) { s.first = min(first, s.total) }

func (s *Span) First() uint64   { return s.first }
func (s *Span) Sectors() uint64 { return s.total - s.first }
func (s *Span) ReadOnly() bool  { return s.readOnly }

func (s *Span) Read(sector uint64, dst []byte) bool {
	return Valid(s.Sectors(), sector, len(dst)) && s.move(s.first+sector, dst, false)
}

func (s *Span) Write(sector uint64, src []byte) bool {
	return !s.readOnly && Valid(s.Sectors(), sector, len(src)) && s.move(s.first+sector, src, true)
}

// Size and Whole also have what Narrow leaves out.
func (s *Span) Size() uint64 { return s.total }

func (s *Span) Whole(sector uint64, data []byte, write bool) bool {
	return !(write && s.readOnly) && Valid(s.total, sector, len(data)) && s.move(sector, data, write)
}

// ReadBatch uses the same partition and segment limit as a batch write.
func (s *Span) ReadBatch(sector uint64, dst []byte) bool {
	return ValidBatch(s.Sectors(), sector, len(dst)) && s.move(s.first+sector, dst, false)
}

// WriteBatch retains the disk's bounds, partition offset and protection.
func (s *Span) WriteBatch(sector uint64, src []byte) bool {
	return !s.readOnly && ValidBatch(s.Sectors(), sector, len(src)) && s.move(s.first+sector, src, true)
}

// Check the entire range once in the caller. Never resubmit any part
// of a failed transfer. The device may already have written it.
func (s *Span) move(sector uint64, data []byte, write bool) bool {
	for len(data) > s.limit {
		if !s.mover.Move(sector, data[:s.limit], write) {
			return false
		}
		sector += uint64(s.limit / SectorSize)
		data = data[s.limit:]
	}
	return s.mover.Move(sector, data, write)
}
