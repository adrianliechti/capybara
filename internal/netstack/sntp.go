package netstack

// TimeClient asks a server for the time (SNTP, RFC 4330), again and again.
// It has no clock of its own. The kernel gives it monotonic nanoseconds and
// learns how far the wall clock is ahead of them.
type TimeClient struct {
	Built   uint64   // seconds since 1970. No answer is from before
	Server  Endpoint // asked last, without an address if its name has none
	Problem string   // of the last request, or empty
	Next    uint64   // when to send the next one

	state  byte
	tries  byte // without a good answer
	socket int
	port   uint16
	nonce  uint64
	sent   uint64
	name   [253]byte
	length int
}

const (
	resolving = iota + 1
	asking
)

const (
	// The NTP Pool asks products not to have it as their default.
	defaultTimeServer = "time.cloudflare.com"

	timePort   = 123
	timeSize   = 48 // of a request, and the least of an answer
	seconds    = uint64(1e9)
	timeout    = 4 * seconds
	pollEvery  = 1024 * seconds // what NTP settles on
	firstRetry = 15 * seconds   // no client may ask more often
	maxError   = 5 << 16        // that a server admits, in s/65536
	from1900   = 2208988800     // seconds to 1970
)

// Name is the one that the server was looked up by, or empty.
func (c *TimeClient) Name() []byte { return c.name[:c.length] }

func (c *TimeClient) Busy() bool { return c.state != 0 }

// Start sends a request to the server that a text describes, which is
// HOST[:PORT] or off. Without one it asks the router's choice and, if that
// does not help, a public server. The nonce is a random number. A request that
// still waits for its answer ends.
func (c *TimeClient) Start(s *Stack, server []byte, nonce, now uint64) {
	if c.owns(s) {
		s.Close(c.socket)
	}
	c.state = 0
	for len(server) > 0 && server[len(server)-1] <= ' ' {
		server = server[:len(server)-1]
	}
	c.nonce, c.length, c.Problem = nonce, 0, ""
	c.Server = Endpoint{Port: timePort}
	switch {
	case string(server) == "off":
		c.Server, c.Next = Endpoint{}, ^uint64(0)
		return
	case len(server) == 0 && s.Time != 0 && c.tries&1 == 0:
		c.Server.IP = s.Time
	default:
		if len(server) == 0 {
			server = []byte(defaultTimeServer)
		}
		host, port, ok := splitPort(server)
		if !ok {
			c.length = copy(c.name[:], server)
			c.fail("not a valid name", now)
			return
		}
		c.Server.Port = port
		if c.Server.IP = ParseIP(host); c.Server.IP == 0 {
			c.length = copy(c.name[:], host)
		}
	}
	if c.Server.IP != 0 {
		c.request(s, now)
		return
	}
	var query [512]byte
	n := DNSQuery(query[:], c.Name(), uint16(nonce))
	switch {
	case n == 0:
		c.fail("not a valid name", now)
	case s.DNS == 0:
		c.fail("the network has no name server", now)
	default:
		c.send(s, resolving, Endpoint{s.DNS, 53}, query[:n], now)
	}
}

func splitPort(b []byte) (host []byte, port uint16, ok bool) {
	for i, ch := range b {
		if ch != ':' {
			continue
		}
		n := 0
		for _, digit := range b[i+1:] {
			if digit < '0' || digit > '9' || n > 65535 {
				return nil, 0, false
			}
			n = n*10 + int(digit-'0')
		}
		return b[:i], uint16(n), n > 0 && n < 65536
	}
	return b, timePort, true
}

func (c *TimeClient) request(s *Stack, now uint64) {
	// The server returns the time of the request as it is. A random number
	// tells nobody our time, and only who sees it can answer.
	var b [timeSize]byte
	b[0] = 4<<3 | 3 // version, client
	put64(b[40:], c.nonce)
	c.send(s, asking, c.Server, b[:], now)
}

// send uses a new port, to which only the server's answers come.
func (c *TimeClient) send(s *Stack, state byte, to Endpoint, data []byte, now uint64) {
	i, err := s.Open(UDP)
	if err == 0 {
		if err = s.Connect(i, to); err == 0 {
			_, err = s.Write(i, data, Endpoint{})
		}
		if err != 0 {
			s.Close(i)
		}
	}
	if err != 0 {
		c.fail("the network does not reach it", now)
		return
	}
	c.state, c.socket, c.port, c.sent = state, i, s.Local(i).Port, now
}

func (c *TimeClient) fail(problem string, now uint64) {
	c.state, c.Problem = 0, problem
	c.Next = now + min(firstRetry<<min(c.tries, 7), pollEvery)
	c.tries++
}

// owns says whether the socket is still there. A lost address closes all of
// them, and another program may have the number since.
func (c *TimeClient) owns(s *Stack) bool {
	return c.state != 0 && s.Up() && s.sockets[c.socket].proto == UDP && s.sockets[c.socket].port == c.port
}

// Poll looks for the answer. It returns true if there is a good one, and the
// nanoseconds from 1970 to when now was zero.
func (c *TimeClient) Poll(s *Stack, now uint64) (start uint64, ok bool) {
	if c.state == 0 {
		return 0, false
	}
	if !c.owns(s) {
		c.fail("the network went away", now)
		return 0, false
	}
	var b [512]byte
	n, _, err := s.Read(c.socket, b[:])
	switch {
	case err != 0:
		if now-c.sent >= timeout {
			s.Close(c.socket)
			if c.state == resolving {
				c.fail("its address is unknown", now)
			} else {
				c.fail("no answer", now)
			}
		}
	case c.state == resolving:
		var query [512]byte
		size := DNSQuery(query[:], c.Name(), uint16(c.nonce))
		if ip := DNSAnswer(query[:size], b[:n]); ip != 0 {
			s.Close(c.socket)
			c.Server.IP = ip
			c.request(s, now)
		}
	case n >= timeSize && b[0]&7 == 4 && u64(b[24:]) == c.nonce: // else it is not for us
		s.Close(c.socket)
		received, sent, problem := readTime(b[:n], c.Built)
		if problem != "" {
			c.fail(problem, now)
			if b[1] == 0 {
				c.Next = now + pollEvery
			}
			return 0, false
		}
		// Assume that both ways take the same time.
		c.state, c.tries, c.Problem, c.Next = 0, 0, "", now+pollEvery
		return received + (sent-received)/2 - (c.sent + (now-c.sent)/2), true
	}
	return 0, false
}

// readTime returns when the server received the request and when it answered,
// in nanoseconds since 1970, or why its time is of no use.
func readTime(b []byte, built uint64) (received, sent uint64, problem string) {
	received, sent = unixTime(b[32:]), unixTime(b[40:])
	switch {
	case b[1] == 0: // the "kiss of death"
		return 0, 0, "it refuses to answer"
	case b[0]>>6 == 3 || b[1] > 15 || uint64(u32(b[4:]))/2+uint64(u32(b[8:])) > maxError:
		return 0, 0, "it does not know the time itself"
	case received < built*seconds || sent < received:
		return 0, 0, "its time is wrong"
	}
	return received, sent, ""
}

// unixTime converts a timestamp of NTP. Its seconds start again in 2036. The
// first half of them is from then on, as nobody asks for the time before 1968.
func unixTime(b []byte) uint64 {
	whole := uint64(u32(b))
	if whole>>31 == 0 {
		whole += 1 << 32
	}
	if whole < from1900 || u64(b) == 0 { // zero means unknown
		return 0
	}
	return (whole-from1900)*seconds + uint64(u32(b[4:]))*seconds>>32
}

func u64(b []byte) uint64      { return uint64(u32(b))<<32 | uint64(u32(b[4:])) }
func put64(b []byte, v uint64) { put32(b, uint32(v>>32)); put32(b[4:], uint32(v)) }

// Date converts seconds since 1970 to a day of the calendar.
func Date(second uint64) (year, month, day int) {
	// Count from the first of March of the year 0. Leap days then end their
	// years, and the months before a day follow from it.
	days := int(second/86400) + 719468
	era := days / 146097 // of 400 years
	days %= 146097
	year = (days - days/1460 + days/36524 - days/146096) / 365
	days -= year*365 + year/4 - year/100
	month = (5*days + 2) / 153
	day = days - (153*month+2)/5 + 1
	year += era * 400
	if month += 3; month > 12 {
		month, year = month-12, year+1
	}
	return year, month, day
}
