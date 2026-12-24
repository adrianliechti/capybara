// Package input turns local display events into one set of DOOM controls
// per game tic. The browser sends the same layout.
package input

import "github.com/adrianliechti/capybara/internal/display"

// State matches controls in port.h on both little-endian targets.
type State struct {
	Turn    int16
	Buttons byte
	Keys    [16]byte
	Text    byte
}

// USB keyboard usages to the engine's original key numbers.
var keys = [256]byte{
	4: 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm',
	17: 'n', 'o', 'p', 'q', 'r', 's', 't', 'u', 'v', 'w', 'x', 'y', 'z',
	30: '1', '2', '3', '4', '5', '6', '7', '8', '9', '0',
	40: 13, 27, 127, 9, ' ', '-', '=',
	54: ',', '.', '/',
	58: 187, 188, 189, 190, 191, 192, 193, 194, 195, 196, 215, 216,
	72: 255,
	79: 174, 172, 175, 173, // right, left, down, up
	88:  13,
	224: 157, 182, 184, // Ctrl, Shift, Alt
	228: 157, 182, 184,
}

type Local struct {
	held            [256]bool
	previous        [256]bool
	taps            []byte
	buttons, clicks byte
	turn            int
	Typing          bool
	Code            string
}

func (l *Local) Event(e display.Event) {
	if e.Kind == display.Reset {
		*l = Local{}
		return
	}
	if e.Kind == display.Key && e.Code < 256 {
		key := keys[e.Code]
		if e.Value == 0 {
			l.held[e.Code] = false
			return
		}
		if e.Code == 53 { // backtick
			*l = Local{Typing: !l.Typing}
		} else if l.Typing {
			switch key {
			case 27:
				*l = Local{}
			case 13:
				l.Typing = false
			case 127:
				if len(l.Code) > 0 {
					l.Code = l.Code[:len(l.Code)-1]
				}
			default:
				if len(l.Code) < 16 && (key >= 'a' && key <= 'z' || key >= '0' && key <= '9') {
					l.Code += string(key)
				}
			}
		} else if key != 0 && !l.held[e.Code] {
			l.held[e.Code] = true
			// Both sides of a modifier map to the same engine key.
			// Pressing the second one must not interrupt the first.
			for code, held := range l.held {
				if held && code != int(e.Code) && keys[code] == key {
					return
				}
			}
			if len(l.taps) < display.MaxEvents {
				l.taps = append(l.taps, key)
			}
		}
	} else if !l.Typing && e.Kind == display.Button && e.Code < 3 {
		mask := byte(1 << e.Code)
		if e.Value != 0 {
			l.clicks |= mask
			l.buttons |= mask
		} else {
			l.buttons &^= mask
		}
	} else if !l.Typing && e.Kind == display.Motion && e.Code == 0 {
		l.turn += int(e.Value)
	}
}

func (l *Local) Next() State {
	var s State
	if l.Code != "" && !l.Typing {
		copy(s.Keys[:], l.Code)
		l.Code, s.Text = "", 1
		return s
	}
	s.Turn, s.Buttons = int16(max(-8192, min(8191, l.turn))), l.buttons|l.clicks
	l.turn, l.clicks = 0, 0

	// A complete press and release can arrive between two frames. Keep
	// the order and insert a release before a repeated letter in a code.
	var down, waiting [256]bool
	n := 0
	for n < len(l.taps) && n < len(s.Keys) {
		k := l.taps[n]
		if down[k] || l.previous[k] {
			break
		}
		s.Keys[n], down[k] = k, true
		n++
	}
	l.taps = l.taps[:copy(l.taps, l.taps[n:])]
	for _, k := range l.taps {
		waiting[k] = true
	}
	for code, held := range l.held {
		k := keys[code]
		if held && !down[k] && !waiting[k] && n < len(s.Keys) {
			s.Keys[n], down[k] = k, true
			n++
		}
	}
	l.previous = down
	return s
}
