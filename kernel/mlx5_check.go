//go:build baremetal && pcmlx5 && mlx5check

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/mlx5"
	"github.com/adrianliechti/capybara/internal/netstack"
)

const connectXCheck = true
const connectXInfo = false

func (n *connectXNIC) run() string {
	printText("ConnectX offline test, firmware pages ")
	printNumber(uint64(n.Pages))
	put('\n')
	for _, burst := range [...]int{1, 64, 256} {
		start := milliseconds()
		if why := n.Check(burst); why != "" {
			return why
		}
		printText("ConnectX loopback burst ")
		printNumber(uint64(burst))
		printText(", verified ")
		printNumber(mlx5.CheckFrames)
		printText(" frames in ")
		printNumber(milliseconds() - start)
		printText(" ms\n")
	}
	n.printLink()
	start := milliseconds()
	if msg := n.Stream(); msg != "" {
		return msg
	}
	printText("ConnectX DMA verified ")
	printNumber(mlx5.StreamFrames)
	printText(" frames of ")
	printNumber(mlx5.StreamSize)
	printText(" bytes in ")
	printNumber(milliseconds() - start)
	printText(" ms\n")
	n.printLink()
	if n.Checksums {
		if why := n.CheckChecksum(); why != "" {
			return why
		}
		printText("ConnectX checksums verified, corrupt packet detected\n")
	}
	if msg := n.prepareTests(); msg != "" {
		return msg
	}
	trial := checks.pairs[0]
	start = milliseconds()
	if msg := trial.exchange(); msg != "" {
		return msg
	}
	printText("ConnectX TCP verified ")
	printNumber(testAmount)
	printText(" bytes each way in ")
	printNumber(milliseconds() - start)
	printText(" ms, retransmits ")
	printNumber(trial.retries())
	put(10)
	printText("ConnectX TX checksums ")
	printNumber(n.Offloaded)
	printText(" RX good ")
	printNumber(n.Verified)
	put(10)
	n.printLink()
	if up, msg := n.Link(); msg != "" || up {
		return "parallel check needs an isolated port"
	}
	checks.enabled = true
	return ""
}

// Two independent TCP stacks, each with its own MAC and IP address.
// The only route between them is through the adapter. In particular,
// the software switch must not short-circuit a single packet.
type testStation struct {
	netstack.Stack
	port            netstack.Switch
	sockets         [3]netstack.Socket
	bulk            netstack.BulkBuffer
	pattern, buffer [16384]byte
	sent, received  int
	fd              int
}

const testAmount = 512 << 20

func (h *testStation) start(q *mlx5.Queue, m netstack.MAC, last byte) bool {
	h.Attach(h.sockets[:])
	h.AttachBulk(&h.bulk)
	h.port.Connect(q)
	if q.Checksums {
		h.port.TCPOutput = q
	}
	h.Init(&h.port, netstack.Config{MAC: m, Address: 0xc0000200 | netstack.IP(last), Mask: 0xffffff00}, uint32(41+last))
	h.patternFor(last)
	fd, why := h.Open(netstack.TCP)
	h.fd = fd
	return why == 0 && h.port.Join(&h.Stack)
}

func (h *testStation) patternFor(last byte) {
	for i := range h.pattern {
		h.pattern[i] = byte(i*29+(i>>8)) ^ last
	}
}

func (h *testStation) transfer(peer *testStation, send, want int) string {
	if h.sent < send {
		off := h.sent % len(h.pattern)
		if off == 0 {
			// Number the blocks so a stale block cannot pass the check.
			for i := range 4 {
				h.pattern[i] = byte((h.sent / len(h.pattern)) >> (8 * uint(i)))
			}
		}
		p := h.pattern[off:]
		count, err := h.Write(h.fd, p, netstack.Endpoint{})
		if err != 0 && err != netstack.Again {
			return "loopback TCP write failed"
		}
		if err == 0 {
			h.sent += count
		}
	}
	if h.received < want {
		count, _, err := h.Read(h.fd, h.buffer[:])
		if err != 0 && err != netstack.Again {
			return "loopback TCP read failed"
		}
		if err == 0 {
			data := h.buffer[:count]
			for len(data) > 0 {
				off := h.received % len(peer.pattern)
				if off < 4 {
					if data[0] != byte((h.received/len(peer.pattern))>>(8*uint(off))) {
						return "loopback TCP sequence mismatch"
					}
					h.received++
					data = data[1:]
					continue
				}
				ref := peer.pattern[off:]
				k := min(len(data), len(ref))
				if !mlx5.Equal(data[:k], ref[:k]) {
					return "loopback TCP data mismatch"
				}
				h.received += k
				data = data[k:]
			}
		}
	}
	return ""
}

type checkPair struct {
	q                  *mlx5.Queue
	own                mlx5.Queue
	hosts              [2]testStation
	mac                [2][6]byte
	id                 int
	done, acknowledged uint32
	tx0, rx0           uint32
	why                string
}

var checks struct {
	pairs   [mlx5.MaxQueues]*checkPair
	enabled bool
	launch  uint32
}

func (n *connectXNIC) prepareTests() string {
	if up, msg := n.Link(); msg != "" || up {
		return "TCP test needs an isolated port"
	}
	const _ = blockSize - uint64(unsafe.Sizeof(checkPair{}))
	count := max(1, min(wantedCPUs(), len(checks.pairs)))
	var macs [mlx5.MaxQueues * 2][6]byte
	for i := 0; i < 2*count; i++ {
		macs[i] = n.MAC
		if i > 0 {
			macs[i][0] |= 2
			macs[i][5] ^= byte(i)
		}
	}
	if why := n.SetGuests(macs[1 : 2*count]); why != "" {
		return why
	}
	for i := range count {
		_, b := n.regs.Block()
		if len(b) == 0 {
			return "no memory for loopback stacks"
		}
		t := (*checkPair)(unsafe.Pointer(&b[0]))
		checks.pairs[i] = t
		t.id, t.mac[0], t.mac[1] = i, macs[2*i], macs[2*i+1]
		t.q = &n.Queue
		if i != 0 {
			t.q = &t.own
			if msg := n.AddLoopback(t.q, t.mac[0], t.mac[1]); msg != "" {
				return msg
			}
		}
	}
	return ""
}

func (t *checkPair) retries() uint64 { return t.hosts[0].Retransmits + t.hosts[1].Retransmits }

func (t *checkPair) exchange() string {
	q := t.q
	a, b := &t.hosts[0], &t.hosts[1]
	if !a.start(q, t.mac[0], 1+2*byte(t.id)) || !b.start(q, t.mac[1], 2+2*byte(t.id)) {
		return "loopback TCP sockets failed"
	}
	addr := netstack.Endpoint{IP: b.Address, Port: 5201}
	// The initial SYN must use the same time base as subsequent polls.
	start := milliseconds()
	a.port.Poll(start)
	b.port.Poll(start)
	listener := b.fd
	if b.Bind(listener, addr) != 0 || b.Listen(listener, 1) != 0 || a.Connect(a.fd, addr) != netstack.InProgress {
		return "loopback TCP connection failed"
	}
	accepted := false
	for milliseconds()-start < 10000 {
		now := milliseconds()
		a.port.Poll(now)
		b.port.Poll(now)
		q.Flush()
		if t.id == 0 {
			connectX.Poll()
		} else {
			q.Reap()
		}
		if q.Error != "" {
			return q.Error
		}
		a.port.BeginInput()
		b.port.BeginInput()
		for range 256 {
			frame := q.Receive()
			if frame == nil {
				break
			}
			switch netstack.MAC(frame[6:12]) {
			case a.MAC:
				b.port.InputChecked(frame, q.CheckedTCP())
			case b.MAC:
				a.port.InputChecked(frame, q.CheckedTCP())
			default:
				return "unexpected source on isolated port"
			}
			q.Return()
		}
		a.port.EndInput()
		b.port.EndInput()
		if !accepted {
			fd, err := b.Accept(listener)
			if err == netstack.Again {
				continue
			}
			if err != 0 {
				return "loopback TCP accept failed"
			}
			b.fd, accepted = fd, true
		}
		if why := a.transfer(b, testAmount, testAmount); why != "" {
			return why
		}
		if why := b.transfer(a, testAmount, testAmount); why != "" {
			return why
		}
		if a.received == testAmount && b.received == testAmount && q.Drained() {
			return ""
		}
	}
	return "loopback TCP timeout"
}

// Cross a full TCP sequence space and verify data beyond the wrap.
const oneWayAmount = (4 << 30) + (16 << 20)

// Assign each host the source address that steers its frames to its
// peer's queue. Each CPU now runs just one endpoint. No communication
// between the two TCP implementations goes through host memory.
func (t *checkPair) oneWay() string {
	q := t.q
	peer := checks.pairs[t.id^1]
	h, pattern := &t.hosts[0], &t.hosts[1]
	if !h.start(q, peer.mac[0], 1+byte(t.id)) {
		return "peer sockets failed"
	}
	pattern.patternFor(1 + byte(peer.id))
	sender := t.id%2 == 0
	dest := netstack.Endpoint{IP: 0xc0000200 + netstack.IP((t.id|1)+1), Port: 5202}
	start := milliseconds()
	h.port.Poll(start)
	listener := h.fd
	if sender {
		if h.Connect(h.fd, dest) != netstack.InProgress {
			return "peer connect failed"
		}
	} else if h.Bind(listener, dest) != 0 || h.Listen(listener, 1) != 0 {
		return "peer listen failed"
	}
	established := false
	for milliseconds()-start < 15000 {
		h.port.Poll(milliseconds())
		q.Flush()
		if t.id == 0 {
			connectX.Poll()
		} else {
			q.Reap()
		}
		if q.Error != "" {
			return q.Error
		}
		h.port.BeginInput()
		for range 256 {
			b := q.Receive()
			if b == nil {
				break
			}
			if netstack.MAC(b[6:12]) != t.mac[0] {
				return "unexpected source queue"
			}
			h.port.InputChecked(b, q.CheckedTCP())
			q.Return()
		}
		h.port.EndInput()
		if !established {
			if sender {
				if h.Events(h.fd)&netstack.Writable == 0 {
					continue
				}
			} else {
				fd, err := h.Accept(listener)
				if err == netstack.Again {
					continue
				}
				if err != 0 {
					return "peer accept failed"
				}
				h.fd = fd
			}
			established = true
		}
		if sender {
			if why := h.transfer(pattern, oneWayAmount, 0); why != "" {
				return why
			}
			// Wait for every ACK sent through the adapter. The receiver
			// publishes the final count only after comparing the payload.
			if h.sent == oneWayAmount && q.Transmitted() {
				n := load32(uintptr(unsafe.Pointer(&peer.acknowledged)))
				if _, got := q.Counts(); n != 0 && got-t.rx0 == n {
					return ""
				}
			}
		} else {
			if why := h.transfer(pattern, 0, oneWayAmount); why != "" {
				return why
			}
			if h.received == oneWayAmount && q.Transmitted() {
				sent, _ := q.Counts()
				barrier()
				store32(uintptr(unsafe.Pointer(&t.acknowledged)), sent-t.tx0)
				return ""
			}
		}
	}
	return "peer transfer timeout"
}

const (
	parallelDuplex = 1
	singleStream   = 2
	pairedStreams  = 3
	finished       = 0xffffffff
)

func (t *checkPair) run(mode uint32) {
	if mode == parallelDuplex {
		t.why = t.exchange()
	} else {
		t.why = t.oneWay()
	}
}

// There is no startup workload outside the dedicated check image. Only
// CPU zero runs firmware commands, and it waits for every active worker
// before touching its results, reusing buffers or releasing DMA memory.
func checkNetworkCPU(index uint32) {
	if !checks.enabled || index >= mlx5.MaxQueues {
		return
	}
	launch := uintptr(unsafe.Pointer(&checks.launch))
	if index != 0 {
		var last uint32
		for {
			job := load32(launch)
			if job == finished {
				return
			}
			if job == last {
				pause()
				continue
			}
			last = job
			if index >= job&255 {
				continue
			}
			barrier()
			t := checks.pairs[index]
			t.run(job >> 8)
			barrier()
			store32(uintptr(unsafe.Pointer(&t.done)), job)
		}
	}
	count := min(cpuCount, len(checks.pairs))
	ok := checkGroup(parallelDuplex, count)
	if ok && count >= 2 {
		ok = checkGroup(singleStream, 2)
	}
	if ok && count >= 4 {
		ok = checkGroup(pairedStreams, count&^1)
	}
	store32(launch, finished)
	if connectX.stop() && ok {
		printText("ConnectX loopback passed\n")
	} else {
		printText("ConnectX loopback failed\n")
	}
}

func checkGroup(mode uint32, count int) bool {
	if connectX.RequireIsolation() != "" {
		return false
	}
	job := mode<<8 | uint32(count)
	group := checks.pairs[:count]
	for _, t := range group {
		clear(unsafe.Slice((*byte)(unsafe.Pointer(&t.hosts[0])), unsafe.Sizeof(t.hosts)))
		t.tx0, t.rx0 = t.q.Counts()
		t.acknowledged = 0
	}
	start := counter()
	barrier()
	store32(uintptr(unsafe.Pointer(&checks.launch)), job)
	group[0].run(mode)
	for _, p := range group[1:] {
		for load32(uintptr(unsafe.Pointer(&p.done))) != job {
			pause()
		}
	}
	barrier()
	us := (counter() - start) * 1000000 / frequency()
	var retries, frames uint64
	ok := true
	for _, p := range group {
		sent, got := p.q.Counts()
		dst := p
		if mode != parallelDuplex {
			dst = group[p.id^1]
		}
		_, delivered := dst.q.Counts()
		if p.why != "" || !p.q.Transmitted() || sent-p.tx0 != delivered-dst.rx0 {
			printText("ConnectX queue ")
			printNumber(uint64(p.id))
			put(' ')
			printText(p.why)
			printText(" sent ")
			printNumber(uint64(sent - p.tx0))
			printText(" received ")
			printNumber(uint64(got - p.rx0))
			printText(" written ")
			printNumber(uint64(p.hosts[0].sent))
			printText(" read ")
			printNumber(uint64(p.hosts[0].received))
			put(10)
			ok = false
		}
		retries += p.retries()
		frames += uint64(got - p.rx0)
	}
	if ok {
		total := 2 * count * testAmount
		if mode == parallelDuplex {
			printText("ConnectX duplex queues ")
		} else {
			total = count / 2 * oneWayAmount
			printText("ConnectX one-way queues ")
		}
		printNumber(uint64(count))
		printText(", verified ")
		printNumber(uint64(total))
		printText(" TCP bytes in ")
		printNumber(us)
		printText(" us, retransmits ")
		printNumber(retries)
		printText(", frames ")
		printNumber(frames)
		put(10)
	}
	return ok
}
