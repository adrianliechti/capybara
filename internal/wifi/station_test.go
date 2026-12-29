package wifi

import (
	"bytes"
	stdaes "crypto/aes"
	stdhmac "crypto/hmac"
	"crypto/pbkdf2"
	stdsha1 "crypto/sha1"
	"encoding/binary"
	"testing"
)

var (
	clientMAC = [6]byte{2, 0, 0, 0, 0, 1}
	apMAC     = [6]byte{2, 0, 0, 0, 0, 9}
	otherMAC  = [6]byte{2, 0, 0, 0, 0, 7}
)

// accessPoint is the other side, with the crypto packages of Go.
type accessPoint struct {
	t             *testing.T
	s             *Station
	name          string
	pmk           []byte // nil if open
	rsn           string
	channel       byte
	tuned         byte
	queue         [][]byte
	anonce        []byte
	kck, kek, tk  []byte
	gtk           []byte
	replay        uint64
	pair, group   ccmp
	joined        bool
	got           [][]byte
	mute          bool
	lying         string // another RSN element in the third message
	sent          int
	associated    bool
	protectedLast bool
}

func (a *accessPoint) Tune(c byte) bool { a.tuned = c; return true }
func (a *accessPoint) Follow([6]byte)   {}
func (a *accessPoint) Random(b []byte)  { copy(b, random(len(b))) }
func (a *accessPoint) air(f []byte)     { a.queue = append(a.queue, f) }
func (a *accessPoint) head(kind byte) []byte {
	return append(append(append([]byte{kind, 0, 0, 0}, clientMAC[:]...), append(apMAC[:], apMAC[:]...)...), 0, 0)
}

func (a *accessPoint) Send(f []byte) bool {
	a.sent++
	if a.mute || a.tuned != a.channel {
		return true
	}
	f = bytes.Clone(f)
	switch f[0] {
	case 0x40:
		b := append(a.head(0x50), make([]byte, 8)...)
		flags := byte(1)
		if a.rsn != "" {
			flags |= 0x10
		}
		b = append(b, 100, 0, flags, 0, 0, byte(len(a.name)))
		b = append(append(b, a.name...), 3, 1, a.channel)
		a.air(append(b, a.rsn...))
	case 0xb0:
		a.air(append(a.head(0xb0), 0, 0, 2, 0, 0, 0))
	case 0x00:
		if a.pmk != nil && !bytes.HasSuffix(f, []byte(ownRSN)) {
			a.t.Error("no RSN element in the request")
		}
		a.air(append(a.head(0x10), 1, 0, 0, 0, 1, 0xc0))
		a.associated = true
		if a.pmk != nil {
			a.first()
		}
	case 0x08:
		a.data(f)
	}
	return true
}

func (a *accessPoint) first() {
	a.anonce = random(32)
	a.eapol(0x008a, a.anonce, nil, nil)
}

func (a *accessPoint) eapol(info uint16, nonce, data, kck []byte) {
	a.replay++
	b := make([]byte, 99+len(data))
	b[0], b[1], b[4] = 2, 3, 2
	binary.BigEndian.PutUint16(b[2:], uint16(len(b)-4))
	binary.BigEndian.PutUint16(b[5:], info)
	binary.BigEndian.PutUint64(b[9:], a.replay)
	copy(b[17:], nonce)
	binary.BigEndian.PutUint16(b[97:], uint16(len(data)))
	copy(b[99:], data)
	if kck != nil {
		m := stdhmac.New(stdsha1.New, kck)
		m.Write(b)
		copy(b[81:], m.Sum(nil)[:16])
	}
	a.toClient(clientMAC, apMAC, append([]byte{0x88, 0x8e}, b...), a.joined)
}

func (a *accessPoint) toClient(to, from [6]byte, body []byte, protect bool) {
	f := a.head(0x08)
	f[1] = 2
	copy(f[4:], to[:])
	copy(f[16:], from[:])
	if protect {
		f = append(f, make([]byte, 8)...)
	}
	f = append(append(f, snap...), body...)
	if protect {
		n := len(f)
		f = append(f, make([]byte, 8)...)
		if to[0]&1 != 0 {
			a.group.seal(f, 24, n)
			f[27] |= 1 << 6
		} else {
			a.pair.seal(f, 24, n)
		}
	}
	a.air(f)
}

func wrap(kek, plain []byte) []byte {
	c, _ := stdaes.NewCipher(kek)
	n := len(plain) / 8
	out := append(bytes.Repeat([]byte{0xa6}, 8), plain...)
	for j := range 6 {
		for i := 1; i <= n; i++ {
			b := append(bytes.Clone(out[:8]), out[8*i:8*i+8]...)
			c.Encrypt(b, b)
			binary.BigEndian.PutUint64(b, binary.BigEndian.Uint64(b)^uint64(n*j+i))
			copy(out, b[:8])
			copy(out[8*i:], b[8:])
		}
	}
	return out
}

func (a *accessPoint) third() {
	data := []byte(a.rsn)
	if a.lying != "" {
		data = []byte(a.lying)
	}
	data = a.withGroup(data)
	a.eapol(0x13ca, a.anonce, wrap(a.kek, data), a.kck)
}

func (a *accessPoint) withGroup(data []byte) []byte {
	data = append(append(data, 0xdd, 22, 0, 0x0f, 0xac, 1, 1, 0), a.gtk...)
	if len(data)%8 != 0 {
		data = append(data, 0xdd)
		for len(data)%8 != 0 {
			data = append(data, 0)
		}
	}
	return data
}

func (a *accessPoint) data(f []byte) {
	a.protectedLast = f[1]&0x40 != 0
	var body []byte
	if a.protectedLast {
		if body = a.pair.open(f, 24); body == nil {
			a.t.Error("the access point cannot read a frame")
			return
		}
	} else {
		body = f[24:]
	}
	if string(body[6:8]) != "\x88\x8e" {
		a.got = append(a.got, append(append(bytes.Clone(f[16:22]), f[10:16]...), body[6:]...))
		return
	}
	e := body[8:]
	mic := bytes.Clone(e[81:97])
	clear(e[81:97])
	info := binary.BigEndian.Uint16(e[5:])
	if info == 0x010a {
		seed := append(append(append(bytes.Clone(clientMAC[:]), apMAC[:]...), min2(a.anonce, e[17:49])...), max2(a.anonce, e[17:49])...)
		var out []byte
		for i := range 3 {
			m := stdhmac.New(stdsha1.New, a.pmk)
			m.Write([]byte("Pairwise key expansion\x00"))
			m.Write(seed)
			m.Write([]byte{byte(i)})
			out = m.Sum(out)
		}
		a.kck, a.kek, a.tk = out[:16], out[16:32], out[32:48]
	}
	m := stdhmac.New(stdsha1.New, a.kck)
	m.Write(e)
	if !bytes.Equal(m.Sum(nil)[:16], mic) {
		return // the wrong password
	}
	switch info {
	case 0x010a:
		a.third()
	case 0x030a:
		if !a.joined || !bytes.Equal(a.pair.key[:], a.tk) {
			a.pair.install(a.tk, 0)
		}
		a.group.install(a.gtk, 0)
		a.joined = true
	case 0x0302:
		a.group.install(a.gtk, 0)
	default:
		a.t.Errorf("answer %04x", info)
	}
}

func min2(a, b []byte) []byte {
	if bytes.Compare(a, b) < 0 {
		return a
	}
	return b
}
func max2(a, b []byte) []byte {
	if bytes.Compare(a, b) < 0 {
		return b
	}
	return a
}

func newAccessPoint(t *testing.T, name, password string) *accessPoint {
	a := &accessPoint{t: t, s: new(Station), name: name, channel: 6, gtk: random(16)}
	if password != "" {
		a.pmk, _ = pbkdf2.Key(stdsha1.New, password, []byte(name), 4096, 32)
		a.rsn = "\x30\x14\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x02\x0c\x00"
	}
	a.s.Init(a, clientMAC)
	return a
}

// run passes time and frames, and returns what the client received.
func (a *accessPoint) run(from, to uint32) (packets [][]byte) {
	for now := from; now < to; now += 20 {
		a.s.Tick(now)
		if a.joined && now%100 == 0 {
			a.beacon()
		}
		for len(a.queue) != 0 {
			f := a.queue[0]
			a.queue = a.queue[1:]
			if p := a.s.Receive(f, -50, now); p != nil {
				packets = append(packets, bytes.Clone(p))
			}
		}
	}
	return packets
}

func (a *accessPoint) beacon() {
	if !a.mute {
		b := append(a.head(0x80), make([]byte, 8)...)
		a.air(append(append(b, 100, 0, 0x11, 0, 0, byte(len(a.name))), a.name...))
	}
}

func join(t *testing.T, a *accessPoint, password string) {
	t.Helper()
	var key *Key
	if password != "" {
		k, ok := NewKey([]byte(password), []byte(a.name))
		if !ok {
			t.Fatal("key")
		}
		key = &k
	}
	a.s.Join([]byte(a.name), key, 0)
}

var packet = append(append(append(bytes.Clone(otherMAC[:]), clientMAC[:]...), 8, 0), "an IP packet"...)

func TestJoinAndTalk(t *testing.T) {
	for _, password := range []string{"", "correct horse"} {
		a := newAccessPoint(t, "Home", password)
		join(t, a, password)
		a.run(0, 3000)
		if a.s.State != Up {
			t.Fatalf("%q: state %d, %s", password, a.s.State, a.s.Failure)
		}
		if !a.s.Send(packet) || len(a.got) != 1 || !bytes.Equal(a.got[0], packet) || a.protectedLast != (password != "") {
			t.Fatalf("%q: sent %q", password, a.got)
		}
		a.toClient(clientMAC, otherMAC, append([]byte{8, 0}, "answer"...), a.joined)
		a.toClient(broadcast, otherMAC, append([]byte{8, 6}, "everybody"...), a.joined)
		got := a.run(3000, 3100)
		if len(got) != 2 || string(got[0][14:]) != "answer" || string(got[1][14:]) != "everybody" || [6]byte(got[1]) != broadcast || [6]byte(got[0][6:]) != otherMAC {
			t.Fatalf("%q: received %q", password, got)
		}
	}
}

func TestRefusals(t *testing.T) {
	for name, change := range map[string]func(*accessPoint){
		"password":  func(a *accessPoint) { a.pmk = random(32) },
		"downgrade": func(a *accessPoint) { a.lying = ownRSN },
		"open twin": func(a *accessPoint) { a.rsn = "" },
		"only WPA3": func(a *accessPoint) {
			a.rsn = "\x30\x14\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x08\xc0\x00"
		},
		"missing": func(a *accessPoint) { a.name = "Another" },
		"silent":  func(a *accessPoint) { a.mute = true },
	} {
		a := newAccessPoint(t, "Home", "correct horse")
		key, _ := NewKey([]byte("correct horse"), []byte("Home"))
		change(a)
		a.s.Join([]byte("Home"), &key, 0)
		a.run(0, 12000)
		if a.s.State == Up || a.s.Failure == "" || a.s.Send(packet) {
			t.Errorf("%s: state %d, %q", name, a.s.State, a.s.Failure)
		}
	}
}

// Whoever repeats the third message must not get a counter to start over.
func TestKeyIsInstalledOnce(t *testing.T) {
	a := newAccessPoint(t, "Home", "correct horse")
	join(t, a, "correct horse")
	a.run(0, 3000)
	for range 5 {
		a.s.Send(packet)
	}
	before := a.s.keys.pair.next
	a.third()
	a.run(3000, 3100)
	if a.s.keys.pair.next <= before || a.s.State != Up {
		t.Fatalf("counter %d after %d", a.s.keys.pair.next, before)
	}
	if !a.s.Send(packet) || len(a.got) != 6 {
		t.Error("the connection broke")
	}
}

func TestNewKeys(t *testing.T) {
	a := newAccessPoint(t, "Home", "correct horse")
	join(t, a, "correct horse")
	a.run(0, 3000)
	old := a.s.keys.pair.key
	a.first()
	a.run(3000, 3100)
	if a.s.keys.pair.key == old || !a.s.Send(packet) || len(a.got) != 1 {
		t.Fatal("no new pairwise key")
	}
	a.gtk = random(16)
	a.eapol(0x1382, nil, wrap(a.kek, a.withGroup(nil)), a.kck)
	a.run(3100, 3200)
	a.toClient(broadcast, otherMAC, []byte{8, 6, 'x'}, true)
	if got := a.run(3200, 3300); len(got) != 1 {
		t.Fatal("no new group key")
	}
}

func TestForeignFrames(t *testing.T) {
	a := newAccessPoint(t, "Home", "correct horse")
	join(t, a, "correct horse")
	a.run(0, 3000)
	a.toClient(clientMAC, otherMAC, []byte{8, 0, 'x'}, false) // without protection
	a.toClient(clientMAC, otherMAC, []byte{8, 0, 'x'}, true)
	good := a.queue[1]
	cut := bytes.Clone(good)
	cut[22] |= 1 // a fragment
	again := bytes.Clone(good)
	a.queue = [][]byte{a.queue[0], cut, good, again}
	if got := a.run(3000, 3020); len(got) != 1 {
		t.Fatalf("received %d", len(got))
	}
	a.anonce = random(32)
	a.toClient(clientMAC, apMAC, append([]byte{0x88, 0x8e}, make([]byte, 99)...), false)
	a.run(3020, 3100)
	if a.s.State != Up || !a.s.Send(packet) {
		t.Error("an open message ended the session")
	}
}

func TestComesBack(t *testing.T) {
	a := newAccessPoint(t, "Home", "correct horse")
	join(t, a, "correct horse")
	a.run(0, 3000)
	a.mute = true
	a.run(3000, 14000)
	if a.s.State == Up || a.s.Failure == "" {
		t.Fatal("still up without the access point")
	}
	a.mute, a.joined, a.replay = false, false, 0
	a.run(14000, 40000)
	if a.s.State != Up {
		t.Fatal(a.s.State, a.s.Failure)
	}
	a.s.Leave()
	if a.s.Send(packet) || a.s.target != (Profile{}) {
		t.Error("still there after Leave")
	}
}

// An access point says goodbye to the last session of a device when it hears of
// the next one.
func TestLateGoodbye(t *testing.T) {
	for _, state := range []State{Authenticating, Associating, Proving} {
		a := newAccessPoint(t, "Home", "correct horse")
		join(t, a, "correct horse")
		var now uint32
		for ; a.s.State != state; now++ {
			a.s.Tick(now)
			for a.s.State != state && len(a.queue) != 0 {
				a.s.Receive(a.queue[0], -50, now)
				a.queue = a.queue[1:]
			}
			if now > 3000 {
				t.Fatal("not in state", state)
			}
		}
		bye := append(a.head(0xa0), 8, 0)
		copy(bye[4:], clientMAC[:])
		a.s.Receive(bye, -50, now)
		a.run(now, now+1500)
		if a.s.State != Up || a.s.Failure != "" {
			t.Errorf("after one in state %d: %d, %s", state, a.s.State, a.s.Failure)
		}
		a.s.Receive(bye, -50, now+1500)
		if a.s.State == Up {
			t.Error("does not notice the end")
		}
	}
}

func TestNoAllocations(t *testing.T) {
	a := newAccessPoint(t, "Home", "correct horse")
	join(t, a, "correct horse")
	a.run(0, 3000)
	a.mute = true
	silent := &nullRadio{}
	a.s.radio = silent
	if n := testing.AllocsPerRun(100, func() { a.s.Send(packet) }); n != 0 {
		t.Errorf("%v for each packet", n)
	}
}

type nullRadio struct{}

func (*nullRadio) Tune(byte) bool   { return true }
func (*nullRadio) Send([]byte) bool { return true }
func (*nullRadio) Follow([6]byte)   {}
func (*nullRadio) Random([]byte)    {}

func FuzzReceive(f *testing.F) {
	seed := newAccessPoint(&testing.T{}, "Home", "")
	seed.tuned = 6
	seed.Send([]byte{0x40})
	f.Add(seed.queue[0], byte(1))
	f.Add(append(append([]byte{8, 2}, make([]byte, 22)...), "\xaa\xaa\x03\x00\x00\x00\x88\x8e\x02\x03"...), byte(4))
	f.Fuzz(func(t *testing.T, frame []byte, state byte) {
		var s Station
		s.Init(&nullRadio{}, clientMAC)
		s.State = State(state % 6)
		s.keys.up = state&64 != 0
		s.keys.offerSet = state&32 != 0
		for i := range s.keys.group {
			s.keys.group[i].install(make([]byte, 16), 0)
		}
		if len(frame) > maxFrame {
			return
		}
		s.Receive(frame, 0, 0)
	})
}
