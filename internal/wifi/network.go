// Package wifi joins a wireless network that has WPA2 and a password. It has
// no driver: a Radio sends and receives the frames of IEEE 802.11. Nothing in
// here allocates memory.
package wifi

import "unicode/utf8"

const (
	MaxName = 32

	elementName    = 0
	elementRates   = 1
	elementChannel = 3
	elementRSN     = 48
	elementMore    = 50

	needsProtection = 0x0040 // management frames, in the RSN capabilities
)

// element is a copy of one from a frame, with its two bytes of header.
type element struct {
	data [66]byte
	size int
}

func (e *element) bytes() []byte { return e.data[:e.size] }

func (e *element) set(b []byte) bool {
	if len(b) > len(e.data) {
		return false
	}
	e.size = copy(e.data[:], b)
	return true
}

type Security byte

const (
	Open Security = iota
	Password
	Unsupported // WEP, the first WPA, only WPA3, or accounts of a company
)

type Network struct {
	name     [MaxName]byte
	nameSize int
	BSSID    [6]byte
	Channel  byte
	Signal   int8 // dBm, from the radio
	Security Security
	rsn      element
}

func (n *Network) Name() []byte { return n.name[:n.nameSize] }

// PrintName renders an arbitrary SSID on one line without passing control
// characters or malformed UTF-8 through to the terminal.
func PrintName(name []byte, put func(byte)) {
	for len(name) != 0 {
		r, n := utf8.DecodeRune(name)
		if r < 32 || r >= 127 && r < 160 || r == utf8.RuneError && n == 1 || r == 0x2028 || r == 0x2029 {
			put('.')
		} else {
			for _, ch := range name[:n] {
				put(ch)
			}
		}
		name = name[n:]
	}
}

// parseBeacon reads a beacon or the answer to a probe.
func parseBeacon(frame []byte) (n Network, ok bool) {
	const fixed = 24 + 12
	if len(frame) < fixed || frame[0] != 0x80 && frame[0] != 0x50 {
		return n, false
	}
	copy(n.BSSID[:], frame[16:])
	private := little16(frame[34:])&0x10 != 0
	if private {
		n.Security = Unsupported
	}
	for b := frame[fixed:]; len(b) >= 2; {
		size := int(b[1])
		if size > len(b)-2 {
			break // a frame that was cut, which has the main elements
		}
		e, body := b[:2+size], b[2:2+size]
		switch b[0] {
		case elementName:
			if size > MaxName {
				return n, false
			}
			n.nameSize = copy(n.name[:], body)
		case elementChannel:
			if size == 1 {
				n.Channel = body[0]
			}
		case elementRSN:
			if private && supported(body) && n.rsn.set(e) {
				n.Security = Password
			}
		}
		b = b[2+size:]
	}
	for _, c := range n.Name() {
		if c != 0 {
			return n, true
		}
	}
	return n, false // hidden
}

// supported looks for CCMP for all frames, and a password.
func supported(rsn []byte) bool {
	const ccmpSuite, passwordSuite = "\x00\x0f\xac\x04", "\x00\x0f\xac\x02"
	if len(rsn) < 8 || rsn[0] != 1 || rsn[1] != 0 || string(rsn[2:6]) != ccmpSuite {
		return false
	}
	rest := rsn[6:]
	for _, want := range [...]string{ccmpSuite, passwordSuite} {
		if len(rest) < 2 {
			return false
		}
		n := int(little16(rest))
		if rest = rest[2:]; n > len(rest)/4 {
			return false
		}
		found := false
		for i := range n {
			found = found || string(rest[4*i:4*i+4]) == want
		}
		if !found {
			return false
		}
		rest = rest[4*n:]
	}
	return len(rest) < 2 || little16(rest)&needsProtection == 0
}

// ownRSN is what this client asks for.
const ownRSN = "\x30\x14\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x02\x00\x00"

// Those of 802.11b and g in units of 500 kbit/s. The top bit is for the ones
// that everybody has to know.
const (
	rates     = "\x01\x08\x82\x84\x8b\x96\x0c\x12\x18\x24"
	moreRates = "\x32\x04\x30\x48\x60\x6c"
)
