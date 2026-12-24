package netstack

import (
	"bytes"
	"testing"
	"time"
)

const (
	built  = 1790000000
	second = uint64(time.Second)
)

// ntpTime writes a time the way servers do, whose seconds have 32 bits.
func ntpTime(b []byte, at time.Time) {
	put32(b, uint32(at.Unix()+from1900))
	put32(b[4:], uint32(uint64(at.Nanosecond())<<32/1e9))
}

func timeReply(request []byte, at time.Time, took time.Duration) []byte {
	b := make([]byte, timeSize)
	b[0], b[1], b[3] = 4<<3|4, 2, 0xe9
	put32(b[4:], 0x100)  // root delay
	put32(b[8:], 0x1000) // root dispersion
	copy(b[24:], request[40:48])
	ntpTime(b[16:], at.Add(-time.Minute))
	ntpTime(b[32:], at)
	ntpTime(b[40:], at.Add(took))
	return b
}

// udp wraps data in the frame that answers another one.
func (w *wire) answer(request, data []byte) []byte {
	b := append(bytes.Clone(request[:42]), data...)
	copy(b[:6], request[6:12])
	copy(b[6:12], request[:6])
	ip, udp := b[14:34], b[34:]
	put16(ip[2:], uint16(len(b)-14))
	copy(ip[12:16], request[30:34])
	copy(ip[16:20], request[26:30])
	put16(ip[10:], 0)
	put16(ip[10:], checksum(ip, 0))
	copy(udp, request[36:38])
	copy(udp[2:], request[34:36])
	put16(udp[4:], uint16(len(udp)))
	put16(udp[6:], 0)
	return b
}

// timeHost is a host that knows its neighbors.
func timeHost() (*Stack, *wire, *TimeClient) {
	s, w := host(15)
	s.neighbors[0] = neighbor{s.Gateway, MAC{2, 0, 0, 0, 0, 2}, ^uint64(0)}
	s.neighbors[1] = neighbor{s.DNS, MAC{2, 0, 0, 0, 0, 3}, ^uint64(0)}
	return s, w, &TimeClient{Built: built}
}

func TestTimeByName(t *testing.T) {
	s, w, c := timeHost()
	now := 5 * second
	c.Start(s, nil, 0x1122334455667788, now)
	query := w.take(t, etherIP)
	if IP(u32(query[30:])) != s.DNS || u16(query[36:]) != 53 || string(c.Name()) != "time.cloudflare.com" {
		t.Fatalf("no question for the default server: %x", query)
	}
	answer := append(bytes.Clone(query[42:]), 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 162, 159, 200, 1)
	answer[2], answer[7] = 0x81, 1
	s.Input(w.answer(query, answer))
	if _, ok := c.Poll(s, now); ok {
		t.Fatal("the time without a server")
	}
	request := w.take(t, etherIP)
	if IP(u32(request[30:])) != 0xa29fc801 || u16(request[36:]) != 123 || len(request) != 42+48 || request[42] != 0x23 ||
		!bytes.Equal(request[43:82], make([]byte, 39)) || u64(request[82:]) != 0x1122334455667788 {
		t.Fatalf("bad request: %x", request)
	}
	// The way takes 20 ms each, and the server 10 ms.
	at := time.Unix(built+1000, 250000000)
	s.Input(w.answer(request, timeReply(request[42:], at.Add(20*time.Millisecond), 10*time.Millisecond)))
	start, ok := c.Poll(s, now+50*uint64(time.Millisecond))
	if want := uint64(at.UnixNano()) - now; !ok || start-want+10 > 20 {
		t.Fatalf("starts at %d, want %d", start, want)
	}
	if c.Busy() || c.Problem != "" || c.Next != now+50*uint64(time.Millisecond)+1024*second || s.sockets[0].proto != 0 {
		t.Fatalf("%+v", c)
	}
}

// reply asks a server by its address and gives its answer to the client.
func reply(t *testing.T, change func(frame []byte) []byte) (*Stack, *TimeClient, uint64, bool) {
	t.Helper()
	s, w, c := timeHost()
	c.Start(s, []byte("10.1.2.3:4123\n"), 0x1122334455667788, second)
	request := w.take(t, etherIP)
	if IP(u32(request[30:])) != 0x0a010203 || u16(request[36:]) != 4123 || len(c.Name()) != 0 {
		t.Fatalf("bad request: %x", request)
	}
	s.Input(change(w.answer(request, timeReply(request[42:], time.Unix(built+5, 0), 0))))
	start, ok := c.Poll(s, second)
	return s, c, start, ok
}

func TestTimeAnswers(t *testing.T) {
	const data = 42
	for name, tc := range map[string]struct {
		change  func(b []byte)
		problem string
		wait    uint64
	}{
		"kiss of death":       {func(b []byte) { b[data+1] = 0; copy(b[data+12:], "DENY") }, "it refuses to answer", 1024},
		"kiss without a time": {func(b []byte) { clear(b[data : data+24]); b[data] = 0xe4; clear(b[data+32:]) }, "it refuses to answer", 1024},
		"unsynchronized":      {func(b []byte) { b[data] |= 0xc0 }, "it does not know the time itself", 15},
		"stratum 16":          {func(b []byte) { b[data+1] = 16 }, "it does not know the time itself", 15},
		"far from its source": {func(b []byte) { b[data+9] = 6 }, "it does not know the time itself", 15},
		"never received":      {func(b []byte) { clear(b[data+32 : data+40]) }, "its time is wrong", 15},
		"never sent":          {func(b []byte) { clear(b[data+40 : data+48]) }, "its time is wrong", 15},
		"sent too early":      {func(b []byte) { ntpTime(b[data+40:], time.Unix(built+4, 0)) }, "its time is wrong", 15},
		"before the build": {func(b []byte) {
			ntpTime(b[data+32:], time.Unix(built-1, 0))
			ntpTime(b[data+40:], time.Unix(built-1, 0))
		}, "its time is wrong", 15},
		"in 1970": {func(b []byte) {
			ntpTime(b[data+32:], time.Unix(0, 0))
			ntpTime(b[data+40:], time.Unix(0, 0))
		}, "its time is wrong", 15},
		"in 1969": {func(b []byte) {
			ntpTime(b[data+32:], time.Unix(-1, 0))
			ntpTime(b[data+40:], time.Unix(-1, 0))
		}, "its time is wrong", 15},
	} {
		s, c, _, ok := reply(t, func(b []byte) []byte { tc.change(b); return b })
		if ok || c.Busy() || c.Problem != tc.problem || c.Next != (1+tc.wait)*second || s.sockets[0].proto != 0 {
			t.Errorf("%s: %v, %q, again after %d s", name, ok, c.Problem, c.Next/second-1)
		}
	}
	// What did not come from the server does not end the request.
	for name, change := range map[string]func(b []byte) []byte{
		"another request": func(b []byte) []byte { b[data+24] ^= 1; return b },
		"another address": func(b []byte) []byte { b[29]++; put16(b[24:], 0); put16(b[24:], checksum(b[14:34], 0)); return b },
		"another port":    func(b []byte) []byte { b[35]++; return b },
		"a client":        func(b []byte) []byte { b[data] = 4<<3 | 3; return b },
		"a broadcast":     func(b []byte) []byte { b[data] = 4<<3 | 5; return b },
		"too short": func(b []byte) []byte {
			b = b[:data+47]
			put16(b[16:], 28+47)
			put16(b[24:], 0)
			put16(b[24:], checksum(b[14:34], 0))
			put16(b[38:], 8+47)
			return b
		},
	} {
		s, c, _, ok := reply(t, change)
		if ok || !c.Busy() {
			t.Errorf("%s: %v, %q", name, ok, c.Problem)
		}
		c.Poll(s, 5*second)
		if c.Busy() || c.Problem != "no answer" || c.Next != 20*second || s.sockets[0].proto != 0 {
			t.Errorf("%s: %q, again at %d s", name, c.Problem, c.Next/second)
		}
	}
}

// The seconds of NTP start again on 7 February 2036.
func TestTimeEras(t *testing.T) {
	for _, date := range []string{"2026-12-24T10:00:00.5Z", "2036-02-07T06:28:15.9Z", "2036-02-07T06:28:17Z", "2040-06-01T00:00:00Z", "2103-01-01T00:00:00Z"} {
		at, err := time.Parse(time.RFC3339Nano, date)
		if err != nil {
			t.Fatal(err)
		}
		_, _, start, ok := reply(t, func(b []byte) []byte {
			ntpTime(b[42+32:], at)
			ntpTime(b[42+40:], at)
			return b
		})
		if got := time.Unix(0, int64(start+second)); !ok || at.Sub(got).Abs() > 2 {
			t.Errorf("%s became %v", date, got.UTC())
		}
	}
}

func TestTimeRetries(t *testing.T) {
	s, w, c := timeHost()
	s.Time = s.Gateway
	now := uint64(0)
	for i, wait := range []uint64{15, 30, 60, 120, 240, 480, 960, 1024, 1024} {
		c.Start(s, nil, uint64(i), now)
		to := IP(u32(w.take(t, etherIP)[30:]))
		if want := []IP{s.Gateway, s.DNS}[i%2]; to != want {
			t.Fatalf("request %d went to %x, want %x", i, to, want)
		}
		now += 3 * second
		c.Poll(s, now)
		if !c.Busy() {
			t.Fatal("gave up too early")
		}
		now += second
		c.Poll(s, now)
		if c.Busy() || c.Problem != []string{"no answer", "its address is unknown"}[i%2] || c.Next != now+wait*second {
			t.Fatalf("request %d: %q, again after %d s", i, c.Problem, (c.Next-now)/second)
		}
		now = c.Next
	}
}

func TestTimeWithoutServer(t *testing.T) {
	s, w, c := timeHost()
	for text, problem := range map[string]string{
		"no name": "not a valid name", "host:": "not a valid name", "host:0": "not a valid name",
		"host:65536": "not a valid name", "host:1x": "not a valid name", ":123": "not a valid name",
		"10.0.2.15": "the network does not reach it", "off\n": "",
	} {
		c.Start(s, []byte(text), 1, 0)
		if c.Busy() || c.Problem != problem || len(w.frames) != 0 || (text == "off\n") != (c.Next == ^uint64(0)) {
			t.Errorf("%q: %q", text, c.Problem)
		}
	}
	s.DNS = 0
	c.Start(s, []byte("a.example"), 1, 0)
	if c.Busy() || c.Problem != "the network has no name server" {
		t.Error(c.Problem)
	}
}

// Losing the address closes all sockets. Another program may get the number.
func TestTimeAfterNetworkLoss(t *testing.T) {
	s, w, c := timeHost()
	c.Start(s, []byte("10.0.2.2"), 7, 0)
	w.take(t, etherIP)
	cfg := s.Config
	s.dropAddress()
	s.Config = cfg
	i := open(t, s, UDP)
	s.Bind(i, Endpoint{Port: 1234})
	c.Poll(s, second)
	if c.Busy() || c.Problem != "the network went away" || !s.Valid(i) {
		t.Fatalf("%q, socket %v", c.Problem, s.Valid(i))
	}
}

func TestTimeAskedTwice(t *testing.T) {
	s, w, c := timeHost()
	c.Start(s, []byte("10.0.2.2"), 7, 0)
	late := w.take(t, etherIP)
	c.Start(s, []byte("10.0.2.2"), 8, second)
	request := w.take(t, etherIP)
	s.Input(w.answer(late, timeReply(late[42:], time.Unix(built+1, 0), 0)))
	if _, ok := c.Poll(s, second); ok || !c.Busy() || s.sockets[1].proto != 0 {
		t.Fatal("the first request is still open")
	}
	s.Input(w.answer(request, timeReply(request[42:], time.Unix(built+2, 0), 0)))
	if start, ok := c.Poll(s, second); !ok || (start+second+1)/second != built+2 {
		t.Fatal("no answer to the second request")
	}
}

func TestDate(t *testing.T) {
	for day := range 60000 {
		want := time.Unix(int64(day)*86400, 0).UTC()
		year, month, d := Date(uint64(day)*86400 + 86399)
		if year != want.Year() || month != int(want.Month()) || d != want.Day() {
			t.Fatalf("%v became %d-%d-%d", want, year, month, d)
		}
	}
}
