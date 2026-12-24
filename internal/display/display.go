// Package display defines the local display and input interface shared by
// the kernel and native programs. It is independent of the device transport.
package display

// Native programs request exclusive access with display=on in the .vm file.
// The source is a tightly packed array of little-endian 0x00RRGGBB pixels.
const (
	MaxEvents  = 128
	SampleRate = 11025
	MaxSamples = 512 // stereo frames per call
	Syscall    = 0x4344
	Open       = 1 // width, height in pixels
	Present    = 2 // address, bytes
	Read       = 3 // address, capacity in events -> events read
	Close      = 4
	Play       = 5 // address, stereo frames (signed 16-bit, 11025 Hz)
)

// Key codes are physical USB HID keyboard usages, including modifiers 224-231.
// Buttons are numbered from the left (0 left, 1 right, 2 middle). Relative
// motion is signed. Reset releases every held key and button after input loss.
type Event struct {
	Kind, Code uint16
	Value      int32
}

const (
	Reset = iota
	Key
	Button
	Motion // code 0 for X, 1 for Y
)

// Queue stores transitions between frames. When full, tell the client to
// release its held keys before passing on fresh events.
type Queue struct {
	events       [MaxEvents]Event
	start, count int
}

func (q *Queue) Push(e Event) {
	if q.count == len(q.events) {
		q.start, q.count = 0, 1
		q.events[0] = Event{Kind: Reset}
	}
	q.events[(q.start+q.count)%len(q.events)] = e
	q.count++
}

func (q *Queue) Read(dst []Event) int {
	n := min(q.count, len(dst))
	for i := 0; i < n; i++ {
		dst[i] = q.events[q.start]
		q.start = (q.start + 1) % len(q.events)
	}
	q.count -= n
	return n
}
