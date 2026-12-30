package netstack

const (
	MaxHosts = 13 // this machine and up to 12 private guest addresses

	// SwitchFrames is how many frames wait on their way between hosts.
	SwitchFrames = 1024
)

// Frame is one of them.
type Frame struct {
	size int
	data [14 + MTU]byte
}

// A Switch has several hosts share one network controller. Each has its own
// MAC and IPv4 address, and sees only frames for these. What one host sends
// to another never gets to the wire. It waits in a queue meanwhile, because a
// Stack cannot take a frame while it sends one.
type Switch struct {
	// TCPOutput can take a header without checksums plus a payload
	// split by the TCP ring boundary. A false result requests the
	// ordinary software path. Only a single host may use this shortcut.
	TCPOutput TCPOutput
	// Segments accepts TCPv4 groups for resolved external destinations.
	Segments TCPSegments
	// CoalesceTCP allows a short burst of consecutive full segments
	// on a local link. The driver must bracket completed descriptors
	// with BeginInput and EndInput.
	CoalesceTCP bool
	// LocalTCPBudget is the number of bytes that connections to peers
	// on the wire may send in one burst. Zero omits the controller cap.
	LocalTCPBudget int
	// Buffers enables optional TCP window growth and pacing. Set once
	// before joining hosts and service the switch with PollMicros.
	Buffers     TCPBuffers
	windowBytes int // extra ring storage across all attached hosts

	share, senders       int    // cached by tcpShare
	micros, nextSend     uint64 // current time and next pacing deadline
	sampleAt             uint64 // first ACK of a delivery sample in microseconds
	inboundAt            uint64 // last data on a paced path, in microseconds
	delivered, bandwidth int    // acknowledged bytes and estimated bytes/ms

	link       Link
	hosts      [MaxHosts]*Stack
	count      int
	batch      bool
	queue      []Frame
	head, tail uint // free running
}

// Connect supplies the network controller.
func (w *Switch) Connect(link Link) {
	w.link, w.TCPOutput, w.Segments = link, nil, nil
	w.CoalesceTCP = false
}

// Attach supplies the memory for the queue. Without it, hosts do not reach
// each other.
func (w *Switch) Attach(queue []Frame) { w.queue = queue }

// Join adds a host, before it starts to use the switch as its link. It fails
// if another one has the same MAC, or if there are too many.
func (w *Switch) Join(s *Stack) bool {
	free := -1
	for i, h := range w.hosts {
		if h == nil && free < 0 {
			free = i
		}
		if h != nil && h.MAC == s.MAC {
			return false
		}
	}
	if free < 0 {
		return false
	}
	s.lan, w.hosts[free] = w, s
	w.count++
	return true
}

func (w *Switch) Leave(s *Stack) {
	for i, h := range w.hosts {
		if h == s {
			s.pendingACK = nil
			w.hosts[i] = nil
			w.count--
		}
	}
}

// Host returns the one in a slot, or nil.
func (w *Switch) Host(i int) *Stack { return w.hosts[i] }

// Hosts is how many there are.
func (w *Switch) Hosts() int { return w.count }

// Has says whether a host other than s has an address, or is about to take it.
func (w *Switch) Has(ip IP, s *Stack) bool {
	if w == nil {
		return false
	}
	for _, h := range w.hosts {
		if h != nil && h != s && (h.Address == ip || h.dhcp.state == probing && h.dhcp.offered == ip) {
			return true
		}
	}
	return false
}

// Send takes a frame from one of the hosts.
func (w *Switch) Send(b []byte) bool {
	if w.count > 1 {
		local := b[0]&1 != 0
		for _, h := range w.hosts {
			local = local || h != nil && h.MAC == MAC(b[:6])
		}
		if local {
			queued := w.tail-w.head < uint(len(w.queue))
			if queued {
				f := &w.queue[w.tail%uint(len(w.queue))]
				f.size = copy(f.data[:], b)
				w.tail++
			}
			if b[0]&1 == 0 {
				return queued
			}
		}
	}
	return w.link.Send(b)
}

// BeginInput groups a bounded set of frames already available to the
// driver. Always call EndInput before waiting for another frame.
func (w *Switch) BeginInput() { w.batch = true }

// EndInput sends any last cumulative ACK. Nothing waits for a timer.
func (w *Switch) EndInput() {
	w.batch = false
	for _, s := range w.hosts {
		if s == nil || s.pendingACK == nil {
			continue
		}
		c := s.pendingACK
		s.pendingACK = nil
		if c.err == 0 {
			s.acknowledge(c)
		}
	}
}

// Input takes a frame from the wire.
func (w *Switch) Input(b []byte) { w.InputChecked(b, false) }

// InputChecked accepts a TCP checksum indication from the physical
// controller. Never trust a guest-to-guest packet or a tunnel here.
func (w *Switch) InputChecked(b []byte, tcpChecked bool) {
	if w.count == 1 && w.hosts[0] != nil {
		w.hosts[0].input(b, tcpChecked, false)
		return
	}
	w.deliver(b)
}

func (w *Switch) deliver(b []byte) {
	if len(b) < 14 {
		return
	}
	for _, h := range w.hosts {
		if h != nil && (b[0]&1 != 0 && h.MAC != MAC(b[6:12]) || h.MAC == MAC(b[:6])) {
			h.Input(b)
		}
	}
}

// Waiting says whether Exchange has something to do.
func (w *Switch) Waiting() bool { return w.head != w.tail }

// Exchange delivers what hosts have sent to each other, and their answers.
// Two hosts that disagree about a connection could go on forever, so the rest
// has to wait for the next time.
func (w *Switch) Exchange() {
	for n := 0; w.head != w.tail && n < len(w.queue); n++ {
		f := &w.queue[w.head%uint(len(w.queue))]
		w.deliver(f.data[:f.size])
		w.head++
	}
}

// Poll advances the timers of all hosts.
func (w *Switch) Poll(now uint64) { w.PollMicros(now * 1000) }

// PollMicros also services the short timers for paced TCP sends.
func (w *Switch) PollMicros(us uint64) {
	w.micros, w.nextSend = us, 0
	now := us / 1000
	w.share = 0
	for _, h := range w.hosts {
		if h != nil {
			h.Poll(now)
		}
	}
}

// DeriveMAC returns the address of a named guest of a machine. It is always
// the same, so a router gives the guest the same IP address again. The second
// bit of a MAC marks it as one that no manufacturer has assigned.
func DeriveMAC(machine MAC, name []byte) MAC {
	const prime = 1099511628211 // of FNV-1a
	hash := uint64(14695981039346656037)
	for _, c := range machine {
		hash = (hash ^ uint64(c)) * prime
	}
	for _, c := range name {
		hash = (hash ^ uint64(c)) * prime
	}
	hash ^= hash >> 32 // the lower half of a short name's hash varies most
	return MAC{byte(hash>>40)&^3 | 2, byte(hash >> 32), byte(hash >> 24), byte(hash >> 16), byte(hash >> 8), byte(hash)}
}

// TCPOutput consumes all three buffers before returning success.
type TCPOutput interface {
	SendTCP(header, first, second []byte) bool
}
