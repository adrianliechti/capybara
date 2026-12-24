//go:build baremetal

package main

import "unsafe"

// VirtIO sound, one stereo output at 11025 Hz. Control requests are
// synchronous during boot. Playback never waits for an audio callback.
const (
	sndInfo    = 0x100
	sndParams  = 0x101
	sndPrepare = 0x102
	sndStart   = 0x104
	sndOK      = 0x8000
	sndS16     = 5
	snd11025   = 2
	sndPeriod  = 256 * 4 // bytes, one 16-bit sample per channel
	sndBuffers = 4
)

type virtioSound struct {
	control, events, tx, rx queue
	request                 [6]uint32
	reply                   [9]uint32
	stream                  uint32
	out                     [sndBuffers]struct {
		stream          uint32
		data            [sndPeriod]byte
		status, latency uint32
	}
	seen    uint16
	busy    uint32
	partial [sndPeriod]byte
	pending int
}

var sound virtioSound

func (d *virtioSound) command(words [6]uint32, size, replySize uint32) bool {
	q := &d.control
	d.request, d.reply = words, [9]uint32{}
	q.desc[0] = descriptor{uint64(uintptr(unsafe.Pointer(&d.request))), size, descNext, 1}
	q.desc[1] = descriptor{uint64(uintptr(unsafe.Pointer(&d.reply))), replySize, descWrite, 0}
	n, ok := q.submit()
	return ok && n == replySize && d.reply[0] == sndOK
}

func (d *virtioSound) init(base uintptr) bool {
	q := &d.control
	if q.startAt(base, 0) != "" {
		return false
	}
	d.events.base, d.tx.base, d.rx.base = base, base, base
	if !q.configure(0, 8, false) || !d.events.configure(1, 8, false) ||
		!d.tx.configure(2, 2*sndBuffers, false) || !d.rx.configure(3, 8, false) {
		q.fail()
		return false
	}
	q.ready()
	// Find a compatible playback stream. Leave capture streams alone.
	for id := range min(q.read(0x104), uint32(8)) {
		if !d.command([6]uint32{sndInfo, id, 1, 32}, 16, 36) {
			break
		}
		ch := d.reply[7]
		if byte(ch) != 0 || byte(ch>>8) > 2 || byte(ch>>16) < 2 ||
			d.reply[3]&(1<<sndS16) == 0 || d.reply[5]&(1<<snd11025) == 0 {
			continue
		}
		params := [6]uint32{sndParams, id, sndBuffers * sndPeriod, sndPeriod, 0, 2 | sndS16<<8 | snd11025<<16}
		if !d.command(params, 24, 4) || !d.command([6]uint32{sndPrepare, id}, 8, 4) ||
			!d.command([6]uint32{sndStart, id}, 8, 4) {
			break
		}
		d.stream = id
		speakers = d
		return true
	}
	if q.base != 0 {
		q.fail()
	}
	return false
}

// Discard any partial period when its owner releases the screen.
func (d *virtioSound) discard() { d.pending = 0 }

// play queues complete periods.
// The device sees only kernel memory until it returns the descriptor.
func (d *virtioSound) play(samples []byte) uint64 {
	q := &d.tx
	if q.base == 0 {
		return inputOutput
	}
	end := q.completed()
	barrier()
	for d.seen != end {
		u := q.used.ring[d.seen%q.size]
		slot := u.id / 2
		if end-d.seen > sndBuffers || u.id%2 != 0 || slot >= sndBuffers ||
			d.busy&(1<<slot) == 0 || u.length != 8 || d.out[slot].status != sndOK {
			q.fail()
			return inputOutput
		}
		d.busy &^= 1 << slot
		d.seen++
	}
	full := (len(samples) + d.pending) / sndPeriod
	if full > sndBuffers-int(q.avail.index-d.seen) {
		return again
	}
	for len(samples) > 0 {
		n := copy(d.partial[d.pending:], samples)
		samples = samples[n:]
		d.pending += n
		if d.pending != sndPeriod {
			break
		}
		var slot uint16
		for d.busy&(1<<slot) != 0 {
			slot++
		}
		b := &d.out[slot]
		b.stream, b.data, b.status = d.stream, d.partial, 0
		d.pending = 0
		id := slot * 2
		q.desc[id] = descriptor{uint64(uintptr(unsafe.Pointer(b))), 4 + sndPeriod, descNext, id + 1}
		q.desc[id+1] = descriptor{uint64(uintptr(unsafe.Pointer(&b.status))), 8, descWrite, 0}
		d.busy |= 1 << slot
		q.publish(id)
	}
	if full > 0 {
		q.notify()
	}
	return 0
}
