package mlx5

import "github.com/adrianliechti/capybara/internal/buffer"

type dataPath struct {
	Checksums               bool
	Offloaded, Verified     uint64
	good                    bool
	held                    bool
	sent, notified, retired uint32
	// One completion retires all sends through the end of a burst.
	// Even single-frame bursts cannot overrun this ring, because
	// unreclaimed frames are limited to slots.
	ends             [slots]uint32
	issued, consumed uint32
	received, posted uint32
	txBank           uint32
	Error            string
	Detail           uint32
	Dropped          uint64
}

func (q *Queue) postBuffers() {
	for i := range slots {
		w := q.dma[rxWQ+i*16:]
		put32(w, packetSize)
		put32(w[4:], q.key)
		put64(w[8:], uint64(i*packetSize))
	}
	q.refill()
}

func (q *Queue) refill() {
	q.io.Publish(&q.dma[rxDone], q.received&0xffffff)
	q.io.Publish(&q.dma[rxDB], uint32(uint16(q.received+slots)))
	q.posted = q.received
}

func (q *Queue) finishInput() {
	if q.active && q.posted != q.received {
		q.refill()
	}
}

func (q *Queue) fail(msg string, detail uint32) {
	q.Error = msg
	q.Detail = detail
	q.active = false
}

// The owner flips on each ring wrap. Payload DMA and the remainder
// of the completion are visible only after observing that transition.
func (q *Queue) completion(at int, counter uint32, want byte, index uint16) []byte {
	pos := at + 64*int(counter&(slots-1))
	c := q.dma[pos : pos+64]
	tag := byte(q.io.Observe(&c[60]))
	if tag&1 != byte(counter>>logRing)&1 || tag>>4 == 15 {
		return nil
	}
	if tag&0xc != 0 || tag>>4 != want || get16(c[60:]) != index {
		q.fail("unexpected completion", uint32(tag)<<24|uint32(c[54])<<16|uint32(c[55])<<8|uint32(want))
		return nil
	}
	return c
}

func (q *Queue) Reap() {
	start := q.consumed
	for q.consumed != q.issued && q.active {
		end := q.ends[q.consumed&(slots-1)]
		if q.completion(txCQ, q.consumed, 0, uint16(end-1)) == nil {
			break
		}
		q.retired = end
		q.consumed++
	}
	if q.consumed != start {
		q.io.Publish(&q.dma[txDone], q.consumed&0xffffff)
	}
}

// Send copies the data before returning. Each work item uses one
// 64-byte block with the first 18 bytes of the frame inline.
func (q *Queue) Send(frame []byte) bool {
	return q.send(frame, nil, nil, 0)
}

// SendTCP takes a complete Ethernet/IPv4/TCP header and up to two
// parts of the TCP send ring. The adapter fills both checksums.
func (q *Queue) SendTCP(header, first, second []byte) bool {
	if !q.Checksums || len(header) < 54 || len(header) > 94 || len(first) > 1460 || len(second) > 1460 ||
		get16(header[12:]) != 0x800 || header[14] != 0x45 || header[23] != 6 ||
		int(get16(header[16:])) != len(header)-14+len(first)+len(second) ||
		(int(header[46]>>4)*4+34) != len(header) || get16(header[20:])&0xbfff != 0 ||
		get16(header[24:]) != 0 || get16(header[50:]) != 0 {
		return false
	}
	if !q.send(header, first, second, 0xc0) {
		return false
	}
	q.Offloaded++
	return true
}

func (q *Queue) send(frame, first, second []byte, cs byte) bool {
	if !q.active || len(frame) < 14 || len(frame)+len(first)+len(second) > 1518 {
		return false
	}
	if q.sent-q.retired >= slots {
		q.Flush()
		q.Reap()
		if !q.active || q.sent-q.retired >= slots {
			return false
		}
	}
	slot := int(q.sent & (slots - 1))
	w := q.dma[txWQ+64*slot : txWQ+64*(slot+1)]
	clear(w)
	put32(w, uint32(uint16(q.sent))<<8|10)
	put32(w[4:], q.tx<<8|4)
	w[20] = cs
	put16(w[28:], 18)
	copy(w[30:48], frame)
	address := (slots + slot) * packetSize
	n := max(60, len(frame)+len(first)+len(second)) - 18
	tail := q.dma[packets+address : packets+address+n]
	copied := buffer.Copy(tail, frame[min(18, len(frame)):])
	if len(first) > 0 {
		copied += buffer.Copy(tail[copied:], first)
	}
	if len(second) > 0 {
		copied += buffer.Copy(tail[copied:], second)
	}
	clear(tail[copied:])
	put32(w[48:], uint32(n))
	put32(w[52:], q.key)
	put64(w[56:], uint64(address))
	q.sent++
	return true
}

func (q *Queue) Flush() {
	q.finishInput()
	if !q.active || q.sent == q.notified {
		return
	}
	at := txWQ + 64*int((q.sent-1)&(slots-1))
	q.dma[at+11] = 8 // request a completion for the last frame only
	q.ends[q.issued&(slots-1)] = q.sent
	q.issued++
	q.io.Publish(&q.dma[txDB+4], uint32(uint16(q.sent)))
	q.io.Barrier()
	first := uint64(get32(q.dma[at:]))<<32 | uint64(get32(q.dma[at+4:]))
	q.io.Ring(q.uar*page+0x800+q.txBank, first)
	q.io.Barrier()
	if q.logBF > 0 && q.logBF <= 9 {
		q.txBank ^= 1 << (q.logBF - 1)
	}
	q.notified = q.sent
}

// Receive transfers a packet to the caller until Return is called.
func (q *Queue) Receive() []byte {
	if q.held {
		return nil
	}
	for range slots {
		if !q.active {
			return nil
		}
		c := q.completion(rxCQ, q.received, 2, uint16(q.received))
		if c == nil {
			q.finishInput()
			return nil
		}
		q.held = true
		size := get32(c[44:])
		if size >= 14 && size <= 1518 {
			at := packets + int(q.received&(slots-1))*packetSize
			end := at + int(size)
			frame := q.dma[at:end:end]
			q.good = false
			if q.Checksums && size >= 54 && get16(frame[12:]) == 0x800 && frame[14] == 0x45 && frame[23] == 6 {
				// Only the physical adapter can supply this status. Require
				// both checksums, plain IPv4 and a TCP classification.
				// Fall back to software on tunnels and ambiguous frames.
				l4 := (c[29] >> 4) & 7
				q.good = c[28]&7 == 7 && c[29]&0x8f == 8 && c[0]&1 == 0 && (l4 == 1 || l4 == 3 || l4 == 4)
				if q.good {
					q.Verified++
				}
			}
			return frame
		}
		q.Dropped++
		q.Return()
	}
	return nil
}

func (q *Queue) Return() {
	if !q.held || !q.active {
		return
	}
	q.held = false
	q.received++
	// The buffers never move. Publish both consumer indices in
	// bounded groups, and flush the tail when polling goes idle.
	if q.received-q.posted >= 32 {
		q.refill()
	}
}

// Poll also reclaims completed sends in the absence of receive traffic.
func (d *Device) Poll() {
	if d.active {
		d.pollEvents()
		d.Reap()
	}
}

func (q *Queue) Pending() uint32 { return q.sent - q.notified }

func (q *Queue) Counts() (uint32, uint32) { return q.retired, q.received }

func (d *Device) Link() (bool, string) {
	if !d.initialized {
		return false, "ConnectX offline"
	}
	out, msg := d.execute(d.request(queryPortState, 0, 16), 20)
	if msg != "" {
		return false, msg
	}
	return out[15]&15 == 1, ""
}

// CheckedTCP is valid only for the outstanding receive buffer.
func (q *Queue) CheckedTCP() bool { return q.active && q.held && q.good }
