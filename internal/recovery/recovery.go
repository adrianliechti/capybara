// Package recovery has what helps a machine to go on by itself: the record
// that memory keeps over a reset, the log of crashes, and the pauses between
// two starts of a guest.
package recovery

// How a run of the kernel ended. A record that still says Running is from one
// that ended without a word.
const (
	Unknown = iota // no record, after power-on
	Running
	Crashed
	Ended // by reboot or poweroff
)

const (
	MaxText = 4 << 10
	MaxLog  = 32 << 10

	// Crashes are in a row if each comes within these seconds from a start,
	// and after so many the guests do not start by themselves.
	stable  = 5 * 60
	MaxRow  = 3
	seconds = 1 // of the first pause of a guest
	longest = 60
	healthy = 10 * 60

	magic = 0x4352415348763032
)

// Record is in memory that a reset leaves alone. All versions of the kernel
// have to agree on it, or the magic number changes.
type Record struct {
	magic, sum uint64
	State      uint32
	Row        uint32 // crashes before this run, one right after the other
	Size       uint32 // of Text, the last output of the console
	Message    uint32 // where the message of the crash starts in it
	Time       uint64 // seconds since 1970
	Ran        uint64 // seconds
	Slot       uint32 // where the version that ran is, see internal/update
	Try        uint32 // the slot that it asked the next start to try
	Text       [MaxText]byte
}

func (r *Record) checksum() uint64 {
	h := uint64(0xcbf29ce484222325)
	add := func(v uint64) { h = (h ^ v) * 0x100000001b3 }
	add(uint64(r.State)<<32 | uint64(r.Row))
	add(uint64(r.Size)<<32 | uint64(r.Message))
	add(r.Time)
	add(r.Ran)
	add(uint64(r.Slot)<<32 | uint64(r.Try))
	for _, b := range r.Text {
		add(uint64(b))
	}
	return h
}

func (r *Record) Seal() { r.magic, r.sum = magic, r.checksum() }

func (r *Record) Valid() bool {
	return r.magic == magic && r.Size <= MaxText && r.Message <= r.Size &&
		r.State >= Running && r.State <= Ended && r.sum == r.checksum()
}

// Next counts the crashes in a row for the run after this one.
func (r *Record) Next() uint32 {
	switch {
	case r.State == Ended:
		return 0
	case r.Ran >= stable:
		return 1
	}
	return min(r.Row, 1<<16) + 1
}

// Tail has the last output of the console.
type Tail struct {
	Count uint64
	Hide  bool // what comes is secret, so only its length is kept
	data  [MaxText]byte
}

func (t *Tail) Put(ch byte) {
	if ch == '\r' {
		return
	}
	if ch != '\n' && (ch < 32 || ch >= 127) {
		ch = '.' // a guest may write anything
	}
	if t.Hide {
		ch = '*'
	}
	t.data[t.Count%MaxText] = ch
	t.Count++
}

// Take copies whole lines, and notes where those from message on start.
func (r *Record) Take(t *Tail, message uint64) {
	at := t.Count - min(t.Count, MaxText)
	if at != 0 {
		for at++; at < min(message, t.Count) && t.data[(at-1)%MaxText] != '\n'; at++ {
		}
	}
	r.Size = uint32(t.Count - at)
	r.Message = uint32(max(at, min(message, t.Count)) - at)
	for i := range r.Size {
		r.Text[i] = t.data[(at+uint64(i))%MaxText]
	}
	clear(r.Text[r.Size:])
}

// Mark starts every entry of the log, on a new line.
const Mark = "=== "

// Log puts an entry before older ones and leaves out those that do not fit.
// It returns the size.
func Log(log, entry, old []byte) int {
	n := copy(log[:MaxLog], entry)
	if len(old) > MaxLog-n {
		end := MaxLog - n
		for end > 0 && !(old[end-1] == '\n' && string(old[end:min(end+len(Mark), len(old))]) == Mark) {
			end--
		}
		old = old[:end]
	}
	return n + copy(log[n:MaxLog], old)
}

// Retry finds the pauses before a guest starts again: 1 s, 2 s and so on, up
// to a minute. They begin anew after one that ran for ten minutes.
type Retry struct{ row uint8 }

func (r *Retry) Next(ran uint64) uint64 {
	if ran >= healthy {
		r.row = 0
	}
	pause := uint64(seconds) << r.row
	if pause >= longest {
		return longest
	}
	r.row++
	return pause
}
