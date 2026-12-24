//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// All deadlines use counter ticks. For a CPU clock, charge time only
// while the kernel is running that process or thread.
type intervalTimer struct{ deadline, interval uint64 }

func (it *intervalTimer) due(now uint64) bool {
	if it.deadline == 0 || now < it.deadline {
		return false
	}
	if it.interval == 0 {
		it.deadline = 0
	} else {
		it.deadline = now + it.interval - (now-it.deadline)%it.interval
	}
	return true
}

type threadClock struct {
	elapsed          uint64
	id, signo, value uint64
	timer            intervalTimer
}

func (p *process) accountTime(t *thread, ticks uint64) {
	p.ran += ticks
	t.elapsed += ticks
	if t.status == unused || p.exited {
		return
	}
	if t.timer.due(t.elapsed) {
		p.queueSignal(t, t.signo, signalInfo{code: -2, value: t.id, status: t.value}) // SI_TIMER
	}
	if p.timers[1].due(p.ran) {
		p.queueSignal(nil, 26, signalInfo{code: 128}) // SIGVTALRM
	}
	if p.timers[2].due(p.ran) {
		p.queueSignal(nil, 27, signalInfo{code: 128}) // SIGPROF
	}
}

func (p *process) clockCall(t *thread, n, id, addr uint64) uint64 {
	div := uint64(1)
	if n == 169 { // gettimeofday
		id, addr, div = 0, id, 1000
		if addr == 0 {
			return 0
		}
	}
	var ns uint64
	switch id {
	case 0, 5:
		ns = system.nanoseconds(counter()) + system.wall
	case 1, 4, 6, 7:
		ns = system.nanoseconds(counter())
	case 2:
		ns = system.nanoseconds(p.ran)
	case 3:
		ns = system.nanoseconds(t.elapsed)
	default:
		return invalid
	}
	if n == 114 { // clock_getres
		if addr == 0 {
			return 0
		}
		ns = (1e9 + p.hz - 1) / p.hz
	}
	ts := p.words(addr, 2, vm.Write)
	if ts == nil {
		return badAddress
	}
	ts[0], ts[1] = ns/1e9, ns%1e9/div
	return 0
}

func (p *process) ticks(sec, sub, units uint64) (uint64, bool) {
	if sub >= units || sec >= (^uint64(0)>>1)/p.hz {
		return 0, false
	}
	return sec*p.hz + (sub*p.hz+units-1)/units, true
}

func (p *process) timerSpec(it *intervalTimer, now, units, set, get uint64, absolute bool) uint64 {
	var next intervalTimer
	if set != 0 {
		in := p.words(set, 4, vm.Read)
		if in == nil {
			return badAddress
		}
		var ok bool
		if next.interval, ok = p.ticks(in[0], in[1], units); !ok {
			return invalid
		}
		if next.deadline, ok = p.ticks(in[2], in[3], units); !ok {
			return invalid
		}
		if next.deadline != 0 && !absolute {
			next.deadline += now
		}
	}
	if get != 0 {
		out := p.words(get, 4, vm.Write)
		if out == nil {
			return badAddress
		}
		left := uint64(0)
		if it.deadline > now {
			left = it.deadline - now
		}
		out[0], out[1] = it.interval/p.hz, it.interval%p.hz*units/p.hz
		out[2], out[3] = left/p.hz, left%p.hz*units/p.hz
	}
	if set != 0 {
		*it = next
		p.kick()
	}
	return 0
}

func (p *process) timerCall(t *thread, n, a, b, c, d uint64) uint64 {
	switch n {
	case 102, 103: // getitimer/setitimer
		if a >= 3 {
			return invalid
		}
		if n == 102 {
			if b == 0 {
				return badAddress
			}
			b, c = 0, b
		} else if b == 0 {
			// Linux treats a nil new_value as disarming this timer.
			result := p.timerSpec(&p.timers[a], p.timerNow(a), 1e6, 0, c, false)
			if result == 0 {
				p.timers[a] = intervalTimer{}
			}
			return result
		}
		return p.timerSpec(&p.timers[a], p.timerNow(a), 1e6, b, c, false)
	case 107: // timer_create, the per-thread CPU timer used by runtime/pprof
		if a != 3 || b == 0 || t.id != 0 {
			return invalid
		}
		ev := p.words(b, 8, vm.Read)
		out := p.user(c, 4, vm.Write)
		if ev == nil || out == nil {
			return badAddress
		}
		sig := uint64(uint32(ev[1]))
		if ev[1]>>32 != 4 || uint32(ev[2]) != uint32(t.tid) || sig == 0 || sig > 64 {
			return invalid
		}
		p.timerID = p.timerID%0x7fffffff + 1
		t.id, t.signo, t.value = p.timerID, sig, ev[0]
		*(*uint32)(unsafe.Pointer(&out[0])) = uint32(t.id)
		return 0
	case 108, 110, 111: // timer_gettime, timer_settime, timer_delete
		for i := range p.threads[:p.threadEnd] {
			thr := &p.threads[i]
			if a == 0 || thr.id != a || thr.status == unused {
				continue
			}
			switch n {
			case 108:
				if b == 0 {
					return badAddress
				}
				return p.timerSpec(&thr.timer, thr.elapsed, 1e9, 0, b, false)
			case 110:
				if b > 1 {
					return invalid
				}
				if c == 0 {
					return badAddress
				}
				return p.timerSpec(&thr.timer, thr.elapsed, 1e9, c, d, b != 0)
			case 111:
				thr.id, thr.timer = 0, intervalTimer{}
				return 0
			}
		}
	}
	return invalid
}

func (p *process) timerNow(which uint64) uint64 {
	if which == 0 {
		return counter()
	}
	return p.ran
}

func (p *process) relativeTimeout(addr uint64) (uint64, uint64) {
	ts := p.words(addr, 2, vm.Read)
	if ts == nil {
		return 0, badAddress
	}
	ticks, ok := p.ticks(ts[0], ts[1], 1e9)
	if !ok {
		return 0, invalid
	}
	return counter() + ticks, 0
}

func (p *process) absoluteTimeout(addr uint64, realtime bool) (uint64, uint64) {
	ts := p.words(addr, 2, vm.Read)
	if ts == nil {
		return 0, badAddress
	}
	if ts[1] >= 1e9 || int64(ts[0]) < 0 {
		return 0, invalid
	}
	if ts[0] > (^uint64(0)-ts[1])/1e9 {
		return ^uint64(0), 0
	}
	ns := ts[0]*1e9 + ts[1]
	if realtime {
		ns -= min(ns, system.wall)
	}
	ticks, ok := p.ticks(ns/1e9, ns%1e9, 1e9)
	if !ok {
		return ^uint64(0), 0
	}
	return ticks, 0
}

func (p *process) nanosleep(t *thread, id, flags, addr, remain uint64) uint64 {
	if id != 0 && id != 1 && id != 7 || flags > 1 {
		return invalid
	}
	var when, err uint64
	if flags == 1 {
		when, err = p.absoluteTimeout(addr, id == 0)
		remain = 0
	} else {
		when, err = p.relativeTimeout(addr)
	}
	if err == 0 && when > counter() {
		t.status, t.deadline, t.ioAddr = sleeping, when, remain
		thisCPU().yield = true
	}
	return err
}
