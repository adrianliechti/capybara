package netstack

import "github.com/adrianliechti/capybara/internal/buffer"

// A span is an interval of bytes in the receive ring beyond the first
// hole. Offsets count from RCV.NXT. Reading the contiguous prefix does not
// move that point in the ring, even when the buffer wraps.
type span struct{ start, end uint32 }

type reassembly struct {
	spans         [8]span // sorted, nonempty and not adjacent
	count, recent uint8
	last          uint32 // offset of a FIN, if any
	hasFIN        bool
}

func (c *Socket) receiveTCP(seq uint32, data []byte, endOfStream bool) {
	start := int(int32(seq - c.next))
	end := start + len(data)
	space := len(c.rx) - c.used
	if c.eof || end < 0 || start >= space {
		return
	}
	if start < 0 {
		data = data[-start:]
		start = 0
	}
	if endOfStream && !c.hasFIN && end < space {
		c.hasFIN, c.last = true, uint32(end)
	}
	if c.hasFIN {
		space = int(c.last)
	}
	end = min(end, space)
	if end > start {
		c.insert(start, end, data[:end-start])
	}
	if c.readClosed {
		c.pop(nil, c.used)
	}
	if c.hasFIN && c.last == 0 {
		c.next++
		c.eof, c.count = true, 0
	}
}

func (c *Socket) insert(start, end int, data []byte) {
	// Locate all adjacent or overlapping spans. Keep the first copy
	// of any duplicated bytes. An extra disjoint span can wait for a
	// retransmission, but the segment that fills the first hole never has to.
	r := c.spans[:c.count]
	i := 0
	for i < len(r) && int(r[i].end) < start {
		i++
	}
	j := i
	for j < len(r) && int(r[j].start) <= end {
		j++
	}
	if start > 0 && i == j && len(r) == len(c.spans) {
		return
	}
	pos := start
	for _, part := range r[i:j] {
		if n := int(part.start); n > pos {
			c.putAt(pos, data[pos-start:n-start])
		}
		pos = max(pos, int(part.end))
	}
	if pos < end {
		c.putAt(pos, data[pos-start:])
	}
	if i < j {
		start = min(start, int(r[i].start))
		end = max(end, int(r[j-1].end))
	}
	if start > 0 {
		copy(c.spans[i+1:], r[j:])
		c.spans[i] = span{uint32(start), uint32(end)}
		c.count = uint8(len(r) - (j - i) + 1)
		c.recent = uint8(i)
		return
	}
	if c.hasFIN {
		end = min(end, int(c.last))
		c.last -= uint32(end)
	}
	c.used += end
	c.next += uint32(end)
	c.count -= uint8(j)
	c.recent = uint8(max(0, int(c.recent)-j))
	for k, part := range r[j:] {
		c.spans[k] = span{part.start - uint32(end), part.end - uint32(end)}
	}
}

func (c *Socket) putAt(offset int, b []byte) {
	at := (c.head + c.used + offset) % len(c.rx)
	n := buffer.Copy(c.rx[at:], b)
	buffer.Copy(c.rx[:], b[n:])
}
