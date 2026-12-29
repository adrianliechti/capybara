package wifi

// The four-way handshake of WPA2 with a password, from the side of a client.
// Everything in here comes from the air, so lengths are never trusted.

const (
	keyInfo   = 5
	keyReplay = 9
	keyNonce  = 17
	keyRSC    = 65
	keyMIC    = 81
	keyLength = 97
	keyData   = 99

	infoPairwise  = 0x0008
	infoInstall   = 0x0040
	infoAck       = 0x0080
	infoMIC       = 0x0100
	infoSecure    = 0x0200
	infoError     = 0x0400
	infoRequest   = 0x0800
	infoEncrypted = 0x1000

	maxKeyFrame = 512
)

// ptk has the keys of one session: for the check of handshake frames, for the
// group key inside them, and for data.
type ptk struct{ check, wrap, data [16]byte }

type handshake struct {
	key            Key
	station, ap    [6]byte
	own, offered   element // RSN elements: ours, and that of the beacon
	snonce, anonce [32]byte
	offer, session ptk // from the first message, and the one in use
	offerSet       bool
	replay         uint64
	replaySet      bool
	pair           ccmp
	group          [4]ccmp
	up, changed    bool // changed until the answer to a new key is on its way
	buf            [maxKeyFrame]byte
}

func (h *handshake) start(key *Key, station, ap [6]byte, own, offered *element) {
	*h = handshake{key: *key, station: station, ap: ap, own: *own, offered: *offered}
}

func (h *handshake) derive() {
	var data [76]byte
	first, second := &h.ap, &h.station
	if less(second[:], first[:]) {
		first, second = second, first
	}
	copy(data[0:], first[:])
	copy(data[6:], second[:])
	low, high := &h.anonce, &h.snonce
	if less(high[:], low[:]) {
		low, high = high, low
	}
	copy(data[12:], low[:])
	copy(data[44:], high[:])
	const label = "Pairwise key expansion\x00"
	var text [len(label) + len(data) + 1]byte
	copy(text[:], label)
	copy(text[len(label):], data[:])
	var mac hmac
	mac.init(h.key[:])
	var out [60]byte
	for i := range 3 {
		text[len(text)-1] = byte(i)
		sum := mac.sum(text[:], nil)
		copy(out[20*i:], sum[:])
	}
	copy(h.offer.check[:], out[:])
	copy(h.offer.wrap[:], out[16:])
	copy(h.offer.data[:], out[32:])
	h.offerSet = true
}

func less(a, b []byte) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// receive takes an EAPOL frame and writes the answer. n is zero if there is
// none. fresh is random, for a new session.
func (h *handshake) receive(frame []byte, fresh *[32]byte, answer *[maxAnswer]byte) (n int) {
	if len(frame) < keyData || frame[1] != 3 || frame[4] != 2 {
		return 0
	}
	size := 4 + int(big16(frame[2:]))
	if size < keyData || size > len(frame) || size > maxKeyFrame {
		return 0
	}
	frame = h.buf[:copy(h.buf[:], frame[:size])]
	info := big16(frame[keyInfo:])
	length := int(big16(frame[keyLength:]))
	if info&7 != 2 || info&infoAck == 0 || info&(infoError|infoRequest) != 0 || length != size-keyData {
		return 0
	}
	replay := uint64(0)
	for _, b := range frame[keyReplay:][:8] {
		replay = replay<<8 | uint64(b)
	}
	if h.replaySet && replay <= h.replay {
		return 0
	}
	if info&infoMIC == 0 {
		if info&infoPairwise == 0 {
			return 0
		}
		// The first message has no proof of who sent it. It only leads to an
		// offer, and the session goes on until the third one confirms it.
		if !h.offerSet || h.anonce != [32]byte(frame[keyNonce:]) {
			h.anonce, h.snonce = [32]byte(frame[keyNonce:]), *fresh
			h.derive()
		}
		return h.answer(answer, infoPairwise|infoMIC, frame[keyReplay:][:8], &h.offer.check, &h.snonce, &h.own)
	}

	pairwise := info&infoPairwise != 0
	keys := &h.session
	if pairwise {
		if !h.offerSet || h.anonce != [32]byte(frame[keyNonce:]) || info&infoInstall == 0 {
			return 0
		}
		keys = &h.offer
	} else if !h.up {
		return 0
	}
	if info&(infoSecure|infoEncrypted) != infoSecure|infoEncrypted || !proven(frame, &keys.check) {
		return 0
	}
	var a aes
	a.init(keys.wrap[:])
	data := frame[keyData:]
	if !a.unwrap(data) {
		return 0
	}
	data = data[8:]
	if pairwise && !h.sameNetwork(data) {
		return 0 // somebody offered less protection than the network has
	}
	index, gtk, found := groupKey(data)
	if !found {
		return 0
	}
	h.replay, h.replaySet = replay, true
	// A key that is in use already must not start over with its counters.
	if pairwise && (!h.up || h.session != h.offer) {
		h.session, h.changed = h.offer, true
	}
	if g := &h.group[index]; !g.ready || g.key != gtk {
		start := uint64(0)
		for i, b := range frame[keyRSC:][:6] {
			start |= uint64(b) << (8 * i)
		}
		g.install(gtk[:], start)
	}
	h.up = true
	reply := uint16(infoMIC | infoSecure)
	if pairwise {
		reply |= infoPairwise
	}
	return h.answer(answer, reply, frame[keyReplay:][:8], &h.session.check, nil, nil)
}

// finish uses a new key for data. The answer that confirms it still has the
// protection from before.
func (h *handshake) finish() {
	if h.changed {
		h.pair.install(h.session.data[:], 0)
		h.changed = false
	}
}

// proven checks the code of a frame, which counts as zero in its own sum.
func proven(frame []byte, key *[16]byte) bool {
	got := [16]byte(frame[keyMIC:])
	clear(frame[keyMIC:][:16])
	want := prove(frame, key)
	bad := byte(0)
	for i := range got {
		bad |= got[i] ^ want[i]
	}
	return bad == 0
}

func prove(frame []byte, key *[16]byte) [16]byte {
	var mac hmac
	mac.init(key[:])
	sum := mac.sum(frame, nil)
	return [16]byte(sum[:16])
}

const maxAnswer = keyData + len(element{}.data)

func (h *handshake) answer(out *[maxAnswer]byte, info uint16, replay []byte, key *[16]byte, nonce *[32]byte, rsn *element) int {
	*out = [maxAnswer]byte{0: 1, 1: 3, 4: 2}
	n := keyData
	put16(out[keyInfo:], info|2)
	copy(out[keyReplay:], replay)
	if nonce != nil {
		copy(out[keyNonce:], nonce[:])
	}
	if rsn != nil {
		n += copy(out[n:], rsn.bytes())
		put16(out[keyLength:], uint16(n-keyData))
	}
	put16(out[2:], uint16(n-4))
	mic := prove(out[:n], key)
	copy(out[keyMIC:], mic[:])
	return n
}

func (h *handshake) sameNetwork(data []byte) bool {
	for len(data) >= 2 && len(data) >= 2+int(data[1]) {
		if e := data[:2+int(data[1])]; e[0] == elementRSN {
			return string(e) == string(h.offered.bytes())
		}
		data = data[2+int(data[1]):]
	}
	return false
}

func groupKey(data []byte) (index int, key [16]byte, ok bool) {
	for len(data) >= 2 && len(data) >= 2+int(data[1]) {
		e := data[2 : 2+int(data[1])]
		if data[0] == 0xdd && len(e) == 6+16 && string(e[:4]) == "\x00\x0f\xac\x01" && e[4]&3 != 0 {
			return int(e[4] & 3), [16]byte(e[6:]), true
		}
		data = data[2+len(e):]
	}
	return 0, key, false
}

func big16(b []byte) uint16    { return uint16(b[0])<<8 | uint16(b[1]) }
func put16(b []byte, v uint16) { b[0], b[1] = byte(v>>8), byte(v) }
func little16(b []byte) uint16 { return uint16(b[0]) | uint16(b[1])<<8 }

// ccmp protects frames with a key and a counter that never repeats.
type ccmp struct {
	aes   aes
	key   [16]byte
	next  uint64     // for the next frame to send
	seen  [17]uint64 // last one received for each priority, and without one
	ready bool
}

const (
	sealBefore = 8
	sealAfter  = 8
)

func (c *ccmp) install(key []byte, seen uint64) {
	*c = ccmp{key: [16]byte(key), next: 1, ready: true}
	c.aes.init(key)
	for i := range c.seen {
		c.seen[i] = seen
	}
}

// parameters are the nonce and the header without its duration, and without
// what a retry changes.
func parameters(header []byte, number uint64, nonce *[13]byte, extra *[30]byte) []byte {
	extra[0], extra[1] = header[0]&0x8f, header[1]&0xc7|0x40
	n := 2 + copy(extra[2:], header[4:])
	extra[20], extra[21] = extra[20]&15, 0
	if n > 22 { // with a priority
		extra[22], extra[23] = extra[22]&15, 0
		nonce[0] = extra[22]
	}
	copy(nonce[1:7], header[10:16])
	for i := range 6 {
		nonce[12-i] = byte(number >> (8 * i))
	}
	return extra[:n]
}

// seal protects a frame whose header is followed by eight free bytes, and then
// by the data. It needs another eight bytes of room at the end.
func (c *ccmp) seal(frame []byte, header, end int) int {
	number := c.next
	c.next++
	frame[1] |= 0x40
	p := frame[header:][:sealBefore]
	p[0], p[1], p[2], p[3] = byte(number), byte(number>>8), 0, 0x20
	p[4], p[5], p[6], p[7] = byte(number>>16), byte(number>>24), byte(number>>32), byte(number>>40)
	var nonce [13]byte
	var extra [30]byte
	tag := c.aes.ccm(&nonce, parameters(frame[:header], number, &nonce, &extra), frame[header+sealBefore:end], true)
	return end + copy(frame[end:], tag[:sealAfter])
}

// open returns the data of a frame that is genuine and new.
func (c *ccmp) open(frame []byte, header int) []byte {
	if !c.ready || len(frame) < header+sealBefore+sealAfter {
		return nil
	}
	p := frame[header:]
	if p[3]&0x20 == 0 {
		return nil
	}
	number := uint64(p[0]) | uint64(p[1])<<8 | uint64(p[4])<<16 | uint64(p[5])<<24 | uint64(p[6])<<32 | uint64(p[7])<<40
	seen := &c.seen[16]
	if header > 24 {
		seen = &c.seen[frame[24]&15]
	}
	if number <= *seen {
		return nil
	}
	var nonce [13]byte
	var extra [30]byte
	end := len(frame) - sealAfter
	data := frame[header+sealBefore : end]
	tag := c.aes.ccm(&nonce, parameters(frame[:header], number, &nonce, &extra), data, false)
	bad := byte(0)
	for i := range sealAfter {
		bad |= tag[i] ^ frame[end+i]
	}
	if bad != 0 {
		return nil
	}
	*seen = number
	return data
}
