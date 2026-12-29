//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/recovery"

// How a guest ended. The launcher in guest/main.go passes on what Roomette
// says about its Linux, and Go's runtime has a status of its own.
const (
	endedWell   = 0 // poweroff
	endedCrash  = 2 // a panic of Roomette, in Go
	endedReboot = 3
	endedKilled = 128 // by the kernel, see crash
	endedPanic  = 253
)

// history is what outlives a process of a guest: how often it was started
// again, and why.
type history struct {
	times uint64
	last  uint64 // how it ended
	retry recovery.Retry
}

// revivals are guests that are to start again.
var revivals [maxProcesses]revival

type revival struct {
	history
	name   [48]byte // the entry is free without one
	at     uint64
	pause  uint64 // seconds
	always bool   // retry even if the next launch fails
	attach bool   // it had the console and gets it back
}

// revive handles a guest reboot or a configured restart. An explicit stop
// always wins. Nobody calls it for a process removed by kill.
func (p *process) revive() *revival {
	code := p.exitCode
	if p.native() && code != endedWell && code != endedKilled {
		code = 1 // native statuses do not encode Roomette crashes or reboots
	}
	restart := p.config.Restart && (code != endedWell || p.config.RestartAlways)
	if p.admin || p.temporary || p.userStop || code != endedReboot && !restart {
		return nil
	}
	for i := range revivals {
		if w := &revivals[i]; w.name[0] == 0 {
			*w = revival{history: p.history, name: p.name, always: p.config.Restart}
			w.wait(code, (counter()-p.started)/p.hz)
			w.attach = attached == p && (w.pause == 0 || p.config.Console)
			return w
		}
	}
	return nil
}

// A restarting console guest still owns the keyboard during the delay.
// Never interpret its keystrokes as shell commands.
func waitingConsole() *revival {
	for i := range revivals {
		if w := &revivals[i]; w.name[0] != 0 && w.attach {
			return w
		}
	}
	return nil
}

func (w *revival) wait(code, ran uint64) {
	w.last, w.pause = code, w.retry.Next(ran)
	if code == endedReboot && w.pause == 1 {
		w.pause = 0
	}
	w.at = counter() + w.pause*frequency()
}

// superviseGuests starts them once their time has come.
func superviseGuests() {
	if capture.active || foreground != nil {
		return
	}
	for i := range revivals {
		if w := &revivals[i]; w.name[0] != 0 && counter() >= w.at {
			w.start()
		}
	}
}

func (w *revival) start() {
	name := nameOf(&w.name)
	capture.active, capture.size = true, 0 // another guest may have the console
	p := loadGuest(name)
	capture.active = false
	if p == nil {
		w.attach = false // leave recovery available while retrying
		if shellReady() {
			put('\n')
			printBytes(name)
			printText(" does not start again: ")
			printBytes(remote.output[:capture.size])
			console.Redraw()
		}
		if w.always {
			w.wait(w.last, 0)
		} else {
			w.name[0] = 0
		}
		return
	}
	p.history = w.history
	p.times++
	// Its log goes on, so it shows how the guest ended.
	for i := range remote.ended {
		if e := &remote.ended[i]; e.name == p.name {
			p.log, p.logged = e.log, e.logged
		}
	}
	redirect = p
	printText("\nCapybara started this guest again after ")
	printEnd(p.last)
	printText(".\n")
	redirect = nil
	attach := w.attach && attached == nil
	w.name[0] = 0
	if attach {
		p.attachGuest(false)
	} else if shellReady() {
		put('\n')
		printBytes(nameOf(&p.name))
		printText(" runs again as process ")
		printNumber(uint64(p.slot + 1))
		printText(".\n")
		console.Redraw()
	}
}

// forget keeps a guest from starting again, and says whether it was to.
func forget(name []byte) bool {
	for i := range revivals {
		if w := &revivals[i]; w.name[0] != 0 && string(nameOf(&w.name)) == string(name) {
			w.name[0] = 0
			if w.attach {
				guestStopped()
			}
			return true
		}
	}
	return false
}

func nameOf(name *[48]byte) []byte {
	n := 0
	for n < len(name) && name[n] != 0 {
		n++
	}
	return name[:n]
}

func printEnd(code uint64) {
	switch code {
	case endedWell:
		printText("a clean exit")
	case endedReboot:
		printText("a reboot")
	case endedPanic:
		printText("a panic of its Linux")
	case endedCrash:
		printText("a crash of Roomette")
	case endedKilled:
		printText("an error for which the kernel ended it")
	default:
		printText("an error")
	}
}

// printPlan says when the guest starts again.
func (w *revival) printPlan() {
	printText("starts again ")
	if left := w.at - min(w.at, counter()); left == 0 {
		printText("now")
	} else {
		printText("in ")
		printNumber(left/frequency() + 1)
		printText(" s")
	}
	printText(", after ")
	printEnd(w.last)
}
