package wifi

// Radio is a driver. Frames begin with the 802.11 header and have no checksum.
type Radio interface {
	// Tune changes the channel.
	Tune(channel byte) bool
	// Send may be called for one frame at a time.
	Send(frame []byte) bool
	// Follow has the radio take frames for this BSSID, and none for zero.
	Follow(bssid [6]byte)
	Random(b []byte)
}

type State byte

const (
	Idle State = iota
	Scanning
	Authenticating
	Associating
	Proving // that both sides know the password
	Up
)

const (
	MaxNetworks = 32
	channels    = 13

	dwell   = 120  // ms for each channel of a scan
	retry   = 400  // ms for an answer
	tries   = 5    // of each step
	early   = 500  // ms, in which no access point gives up a handshake
	silence = 8000 // ms without a beacon until the network is gone

	maxFrame = 2400
)

// Station is a client. Its owner calls Receive for each frame and Tick at least
// every 50 ms, all from one CPU at a time. Up, it is a netstack.Link.
type Station struct {
	radio    Radio
	MAC      [6]byte
	State    State
	Failure  string // why the last attempt to join ended
	Networks [MaxNetworks]Network
	Count    int

	target Profile // stay on this network until Leave

	network  Network
	keys     handshake
	deadline uint32
	heard    uint32
	step     int // tries, or channel
	pause    uint32
	began    uint32 // to prove
	again    bool   // after an end that came early
	waits    bool   // until deadline before the next scan
	sequence uint16
	fresh    [32]byte
	frame    [maxFrame]byte
	packet   [maxFrame]byte
}

func (s *Station) Init(radio Radio, mac [6]byte) { *s = Station{radio: radio, MAC: mac} }

func (s *Station) Network() *Network { return &s.network }

func (s *Station) WantsNetwork() bool { return s.target.size != 0 }

// Join looks for a network and stays in it until Leave. Without a key, it only
// takes one that is open.
func (s *Station) Join(name []byte, key *Key, now uint32) bool {
	if len(name) == 0 || len(name) > MaxName {
		return false
	}
	var p Profile
	p.size = copy(p.name[:], name)
	p.open = key == nil
	if key != nil {
		p.key = *key
	}
	s.Configure(p, true, now)
	return true
}

// Configure follows a saved network until it changes or the caller selects
// the empty profile. Joining also scans, so one scan fulfils both requests.
func (s *Station) Configure(p Profile, scan bool, now uint32) {
	if p != s.target {
		s.Leave()
		if p.size != 0 {
			s.target, s.pause = p, 1000
			scan = true
		}
	}
	if scan {
		s.Failure = ""
		if s.State != Scanning {
			s.Scan(now)
		}
	}
}

func (s *Station) Leave() {
	if s.State > Authenticating {
		s.manage(0xc0, []byte{3, 0}) // deauthentication: leaving
	}
	s.target, s.State, s.Failure = Profile{}, Idle, ""
	s.keys = handshake{}
	s.radio.Follow([6]byte{})
}

// Scan refreshes Networks. A connection does not survive it.
func (s *Station) Scan(now uint32) {
	s.radio.Follow([6]byte{})
	s.State, s.Count, s.step, s.waits = Scanning, 0, 0, false
	s.nextChannel(now)
}

func (s *Station) nextChannel(now uint32) {
	s.step++
	s.radio.Tune(byte(s.step))
	s.deadline = now + dwell
	n := s.header(0x40, broadcast, broadcast)
	n += copy(s.frame[n:], []byte{elementName, 0})
	n += copy(s.frame[n:], rates)
	n += copy(s.frame[n:], moreRates)
	s.radio.Send(s.frame[:n])
}

var broadcast = [6]byte{255, 255, 255, 255, 255, 255}

func passed(now, deadline uint32) bool { return int32(now-deadline) >= 0 }

func (s *Station) Tick(now uint32) {
	switch s.State {
	case Idle:
		if s.WantsNetwork() && s.waits && passed(now, s.deadline) {
			s.Scan(now)
		}
	case Scanning:
		if !passed(now, s.deadline) {
			return
		}
		if s.step < channels {
			s.nextChannel(now)
			return
		}
		s.State = Idle
		if s.WantsNetwork() {
			s.choose(now)
		}
	case Up:
		if passed(now, s.heard+silence) {
			s.fail("the network is gone", now)
		}
	default:
		if passed(now, s.deadline) {
			if s.step++; s.step > tries {
				if s.State == Proving {
					s.fail("no agreement on a key. Is the password right?", now)
				} else {
					s.fail("the network does not answer", now)
				}
				return
			}
			s.request(now)
		}
	}
}

// choose takes the strongest access point with the name and the protection
// that somebody asked for, never one with less.
func (s *Station) choose(now uint32) {
	best := -1
	other := false
	for i := range s.Networks[:s.Count] {
		n := &s.Networks[i]
		if string(n.Name()) != string(s.target.Name()) {
			continue
		}
		if n.Security == Unsupported || (n.Security == Open) != s.target.open {
			other = true
			continue
		}
		if best < 0 || n.Signal > s.Networks[best].Signal {
			best = i
		}
	}
	if best < 0 {
		if other {
			s.fail("the network has another kind of protection", now)
		} else {
			s.fail("no network with this name", now)
		}
		return
	}
	s.network = s.Networks[best]
	if !s.radio.Tune(s.network.Channel) {
		s.fail("the radio cannot use the channel", now)
		return
	}
	s.radio.Follow(s.network.BSSID)
	s.again = false
	s.enter(Authenticating, now)
}

func (s *Station) enter(state State, now uint32) {
	s.State, s.step = state, 1
	s.request(now)
}

func (s *Station) request(now uint32) {
	s.deadline = now + retry
	switch s.State {
	case Authenticating:
		s.manage(0xb0, []byte{0, 0, 1, 0, 0, 0}) // open system, first message
	case Associating:
		n := s.header(0x00, s.network.BSSID, s.network.BSSID)
		capabilities := byte(0x21) // infrastructure, short preamble
		if !s.target.open {
			capabilities |= 0x10
		}
		n += copy(s.frame[n:], []byte{capabilities, 0x04, 10, 0, elementName, byte(s.target.size)})
		n += copy(s.frame[n:], s.target.Name())
		n += copy(s.frame[n:], rates)
		n += copy(s.frame[n:], moreRates)
		if !s.target.open {
			n += copy(s.frame[n:], ownRSN)
		}
		s.radio.Send(s.frame[:n])
	case Proving:
		s.deadline = now + 1000 // the access point begins and repeats
	}
}

func (s *Station) fail(why string, now uint32) {
	if s.State > Associating {
		s.manage(0xc0, []byte{3, 0}) // or it remembers the device
	}
	s.Failure, s.State = why, Idle
	s.keys = handshake{}
	s.radio.Follow([6]byte{})
	// Wait longer after each failure, up to a minute.
	s.waits, s.deadline = true, now+s.pause
	s.pause = min(2*s.pause, 60000)
}

func (s *Station) header(kind byte, to, bssid [6]byte) int {
	clear(s.frame[:24])
	s.frame[0] = kind
	copy(s.frame[4:], to[:])
	copy(s.frame[10:], s.MAC[:])
	copy(s.frame[16:], bssid[:])
	s.sequence++
	s.frame[22], s.frame[23] = byte(s.sequence<<4), byte(s.sequence>>4)
	return 24
}

func (s *Station) manage(kind byte, body []byte) bool {
	n := s.header(kind, s.network.BSSID, s.network.BSSID)
	n += copy(s.frame[n:], body)
	return s.radio.Send(s.frame[:n])
}

// Send takes an Ethernet frame. An access point only accepts those of the
// station itself.
func (s *Station) Send(packet []byte) bool {
	return s.State == Up && len(packet) >= 14 && len(packet) <= 1514 && [6]byte(packet[6:]) == s.MAC &&
		s.data([6]byte(packet), packet[12:14], packet[14:], !s.target.open)
}

const snap = "\xaa\xaa\x03\x00\x00\x00"

func (s *Station) data(to [6]byte, kind, body []byte, protect bool) bool {
	n := s.header(0x08, s.network.BSSID, s.MAC)
	s.frame[1] = 0x01 // to the access point
	copy(s.frame[10:], s.MAC[:])
	copy(s.frame[16:], to[:])
	if protect {
		n += sealBefore
	}
	n += copy(s.frame[n:], snap)
	n += copy(s.frame[n:], kind)
	n += copy(s.frame[n:], body)
	if protect {
		n = s.keys.pair.seal(s.frame[:], 24, n)
	}
	return s.radio.Send(s.frame[:n])
}

// Receive takes a frame of the radio and returns the Ethernet frame in it, if
// there is one, until the next call.
func (s *Station) Receive(frame []byte, signal int8, now uint32) []byte {
	if len(frame) < 24 || len(frame) > maxFrame || frame[0]&3 != 0 {
		return nil
	}
	switch frame[0] & 0x0c {
	case 0x00:
		s.management(frame, signal, now)
	case 0x08:
		if s.State >= Proving && [6]byte(frame[10:]) == s.network.BSSID {
			return s.receiveData(frame, now)
		}
	}
	return nil
}

func (s *Station) management(frame []byte, signal int8, now uint32) {
	if frame[0] == 0x80 || frame[0] == 0x50 {
		n, ok := parseBeacon(frame)
		if s.State == Up && n.BSSID == s.network.BSSID {
			s.heard, s.network.Signal = now, signal
		}
		if s.State != Scanning || !ok || n.Channel == 0 || n.Channel > channels {
			return
		}
		n.Signal = signal
		for i := range s.Networks[:s.Count] {
			if old := &s.Networks[i]; old.BSSID == n.BSSID && string(old.Name()) == string(n.Name()) {
				*old = n
				return
			}
		}
		if s.Count < len(s.Networks) {
			s.Networks[s.Count] = n
			s.Count++
		}
		return
	}
	if [6]byte(frame[4:]) != s.MAC || [6]byte(frame[10:]) != s.network.BSSID || s.State < Authenticating {
		return
	}
	body := frame[24:]
	switch frame[0] {
	case 0xb0:
		if s.State != Authenticating || len(body) < 6 || little16(body) != 0 || little16(body[2:]) != 2 {
			return
		}
		if little16(body[4:]) != 0 {
			s.fail("the access point refuses this device", now)
			return
		}
		s.enter(Associating, now)
	case 0x10:
		if s.State != Associating || len(body) < 6 {
			return
		}
		if little16(body[2:]) != 0 {
			s.fail("the access point refuses the connection", now)
			return
		}
		if s.target.open {
			s.connected(now)
			return
		}
		var own element
		own.size = copy(own.data[:], ownRSN)
		s.keys.start(&s.target.key, s.MAC, s.network.BSSID, &own, &s.network.rsn)
		s.began = now
		s.enter(Proving, now)
	case 0xc0, 0xa0:
		switch {
		case s.State < Proving:
			// It ends an old session, of which this device knows nothing.
		case s.State == Up:
			s.fail("the access point ended the connection", now)
		case !s.again && now-s.began < early:
			s.again = true // as above. It waits for seconds after a wrong key.
			s.enter(Authenticating, now)
		default:
			s.fail("the access point ended the exchange. Is the password right?", now)
		}
	}
}

func (s *Station) connected(now uint32) {
	s.State, s.heard, s.Failure, s.pause = Up, now, "", 1000
}

func (s *Station) receiveData(frame []byte, now uint32) []byte {
	// Only whole frames with data from the access point. Parts of one, and
	// several in one, have been ways around the protection.
	if frame[1]&3 != 2 || frame[1]&0x04 != 0 || frame[0]&0x70 != 0 || frame[22]&15 != 0 {
		return nil
	}
	size := 24
	if frame[0]&0x80 != 0 {
		if size += 2; len(frame) < size || frame[24]&0x80 != 0 {
			return nil
		}
		if frame[1]&0x80 != 0 {
			size += 4 // HT control
		}
	}
	if len(frame) < size {
		return nil
	}
	to, from := [6]byte(frame[4:]), [6]byte(frame[16:])
	group := to[0]&1 != 0
	if to != s.MAC && !group || from == s.MAC {
		return nil
	}
	data := frame[size:]
	protected := frame[1]&0x40 != 0
	if protected {
		if size > 26 || s.target.open || !s.keys.up {
			return nil
		}
		c := &s.keys.pair
		if len(data) < sealBefore {
			return nil
		}
		if group {
			c = &s.keys.group[data[3]>>6]
		} else if data[3]>>6 != 0 {
			return nil
		}
		data = c.open(frame, size)
	}
	if len(data) < 8 || string(data[:6]) != snap {
		return nil
	}
	if data[6] == 0x88 && data[7] == 0x8e {
		if !s.target.open && !group && from == s.network.BSSID && (protected || !s.keys.up) {
			s.prove(data[8:], protected, now)
		}
		return nil
	}
	if s.State != Up || !protected && !s.target.open {
		return nil
	}
	copy(s.packet[0:], to[:])
	copy(s.packet[6:], from[:])
	n := 12 + copy(s.packet[12:], data[6:])
	return s.packet[:n]
}

func (s *Station) prove(message []byte, protected bool, now uint32) {
	s.radio.Random(s.fresh[:]) // in here, since the kernel has no heap
	var answer [maxAnswer]byte
	n := s.keys.receive(message, &s.fresh, &answer)
	if n == 0 {
		return
	}
	s.data(s.network.BSSID, []byte{0x88, 0x8e}, answer[:n], protected)
	s.keys.finish()
	if s.keys.up && s.State == Proving {
		s.connected(now)
	}
}
