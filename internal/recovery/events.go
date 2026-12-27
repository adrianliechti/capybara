package recovery

const EventBytes = 1 << 20

// Events keeps complete system messages in RAM for this boot. The caller
// serializes access. This buffer is independent of the crash console tail.
type Events struct {
	data       [EventBytes]byte
	head, used int
}

// Add makes room by dropping entire old lines. A device's model or label
// must not inject a second entry or a terminal escape into the log.
func (e *Events) Add(prefix, message []byte) {
	if len(prefix)+len(message) >= EventBytes {
		return
	}
	for e.used+len(prefix)+len(message)+1 > EventBytes {
		for {
			ch := e.data[e.head]
			e.head = (e.head + 1) % EventBytes
			e.used--
			if ch == '\n' {
				break
			}
		}
	}
	for _, part := range [2][]byte{prefix, message} {
		for _, ch := range part {
			if ch < 32 || ch == 127 {
				ch = '?'
			}
			e.data[(e.head+e.used)%EventBytes] = ch
			e.used++
		}
	}
	e.data[(e.head+e.used)%EventBytes] = '\n'
	e.used++
}

// Last returns the newest n complete lines in chronological order. The two
// parts are valid until the next Add. An unbounded read needs no scan.
func (e *Events) Last(n uint64) ([]byte, []byte) {
	start := e.head
	end := start + e.used
	if n < uint64(e.used) {
		start = end
		for start > e.head && n > 0 {
			start-- // terminating newline
			for start > e.head && e.data[(start-1)%EventBytes] != '\n' {
				start--
			}
			n--
		}
	}
	if start >= EventBytes {
		return e.data[start-EventBytes : end-EventBytes], nil
	}
	return e.data[start:min(end, EventBytes)], e.data[:max(end-EventBytes, 0)]
}
