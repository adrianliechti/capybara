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
}

// Init takes the size of the whole disk, and uses all of it.
func (s *Span) Init(m Mover, sectors uint64, readOnly bool) {
	*s = Span{mover: m, total: sectors, readOnly: readOnly}
}

// Narrow leaves out what is before a sector.
func (s *Span) Narrow(first uint64) { s.first = min(first, s.total) }

func (s *Span) First() uint64   { return s.first }
func (s *Span) Sectors() uint64 { return s.total - s.first }
func (s *Span) ReadOnly() bool  { return s.readOnly }

func (s *Span) Read(sector uint64, dst []byte) bool {
	return Valid(s.Sectors(), sector, len(dst)) && s.mover.Move(s.first+sector, dst, false)
}

func (s *Span) Write(sector uint64, src []byte) bool {
	return !s.readOnly && Valid(s.Sectors(), sector, len(src)) && s.mover.Move(s.first+sector, src, true)
}

// Size and Whole also have what Narrow leaves out.
func (s *Span) Size() uint64 { return s.total }

func (s *Span) Whole(sector uint64, data []byte, write bool) bool {
	return !(write && s.readOnly) && Valid(s.total, sector, len(data)) && s.mover.Move(sector, data, write)
}
