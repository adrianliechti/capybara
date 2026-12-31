// Package keymap tells what the keys of a keyboard mean. It reads the XKB
// keymaps that a Wayland compositor and its clients share. A key has the
// number of Linux's input events, which is 8 less than in XKB.
package keymap

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

// The keymaps of xkeyboard-config, and the names of X11's symbols:
//
//	xkbcli compile-keymap --layout us | gzip -9n > maps/us.gz
//
//go:embed maps names.gz
var files embed.FS

// Mods are the modifiers of XKB.
type Mods uint32

const (
	Shift Mods = 1 << iota
	Caps
	Ctrl
	Alt
	Num
	Level5
	Super
	AltGr
)

// Sym is a symbol of X11, for example 0x61 of the letter a.
type Sym uint32

// Keymap is the meaning of all keys.
type Keymap struct {
	Text string // in the format of XKB
	keys map[int]key
}

type key struct {
	kind string
	syms []Sym
}

type symbol struct {
	sym Sym
	r   rune
}

var symbols = sync.OnceValues(func() (map[string]Sym, map[Sym]rune) {
	names, runes := map[string]Sym{}, map[Sym]rune{}
	for line := range strings.Lines(unpack("names.gz")) {
		f := strings.Fields(line)
		n, _ := strconv.ParseUint(f[1], 16, 32)
		s := Sym(n)
		names[f[0]] = s
		if len(f) == 3 {
			u := n
			if f[2] != "=" {
				u, _ = strconv.ParseUint(f[2], 16, 32)
			}
			if _, ok := runes[s]; !ok {
				runes[s] = rune(u)
			}
		}
	}
	return names, runes
})

func unpack(name string) string {
	data, err := files.ReadFile(name)
	if err != nil {
		return ""
	}
	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	text, _ := io.ReadAll(r)
	return string(text)
}

// Load returns a keymap of this package: us, gb, de, ch or fr.
func Load(layout string) (*Keymap, error) {
	text := unpack("maps/" + layout + ".gz")
	if text == "" {
		return nil, fmt.Errorf("no keymap %q", layout)
	}
	return Parse(text)
}

// Parse reads the first group of a complete keymap. It takes what types do
// from their names, which are the same in all of them.
func Parse(text string) (*Keymap, error) {
	k := &Keymap{Text: text, keys: map[int]key{}}
	codes := map[string]int{}
	_, rest, ok := strings.Cut(text, "xkb_keycodes")
	names, _, ok2 := strings.Cut(rest, "};")
	if !ok || !ok2 {
		return nil, fmt.Errorf("keymap without keycodes")
	}
	alias := map[string]string{}
	for line := range strings.Lines(names) {
		name, value, ok := strings.Cut(line, "=")
		value = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(value), ";"))
		name = strings.TrimSpace(name)
		if !ok {
			continue
		}
		if a, ok := strings.CutPrefix(name, "alias"); ok {
			alias[strings.TrimSpace(a)] = value
		} else if n, err := strconv.Atoi(value); err == nil && strings.HasPrefix(name, "<") {
			codes[name] = n - 8
		}
	}
	for a, name := range alias {
		if n, ok := codes[name]; ok {
			codes[a] = n
		}
	}
	_, rest, ok = strings.Cut(text, "xkb_symbols")
	if !ok {
		return nil, fmt.Errorf("keymap without symbols")
	}
	for {
		i := strings.Index(rest, "key <")
		if i < 0 {
			break
		}
		rest = rest[i+4:]
		name, body, ok := strings.Cut(rest, "{")
		if !ok {
			break
		}
		body, after, ok := strings.Cut(body, "};")
		if !ok {
			break
		}
		rest = after
		code, ok := codes[strings.TrimSpace(name)]
		if !ok {
			continue
		}
		var e key
		if _, t, ok := strings.Cut(body, "type"); ok {
			if _, t, ok = strings.Cut(t, `"`); ok {
				e.kind, _, _ = strings.Cut(t, `"`)
			}
		}
		if _, list, ok := strings.Cut(body, "symbols[Group1]="); ok {
			body = list
		} else if _, list, ok := strings.Cut(body, "symbols[1]="); ok {
			body = list
		}
		if _, list, ok := strings.Cut(body, "["); ok {
			list, _, _ = strings.Cut(list, "]")
			for s := range strings.SplitSeq(list, ",") {
				e.syms = append(e.syms, parseSym(strings.TrimSpace(s)))
			}
		}
		if len(e.syms) > 0 {
			k.keys[code] = e
		}
	}
	if len(k.keys) == 0 {
		return nil, fmt.Errorf("keymap without keys")
	}
	return k, nil
}

func parseSym(s string) Sym {
	names, _ := symbols()
	if v, ok := names[s]; ok {
		return v
	}
	if u, ok := strings.CutPrefix(s, "U"); ok {
		if n, err := strconv.ParseUint(u, 16, 24); err == nil {
			if n < 0x100 {
				return Sym(n)
			}
			return Sym(1<<24 | n)
		}
	}
	if x, ok := strings.CutPrefix(s, "0x"); ok {
		n, _ := strconv.ParseUint(x, 16, 32)
		return Sym(n)
	}
	return 0
}

// SymOf returns the symbol of a character.
func SymOf(r rune) Sym {
	if r < 0x100 {
		return Sym(r)
	}
	return Sym(1<<24 | r)
}

// Rune returns the character of a symbol, or 0.
func (s Sym) Rune() rune {
	if s >= 0x20 && s < 0x7f || s >= 0xa0 && s < 0x100 {
		return rune(s)
	}
	if s>>24 == 1 {
		return rune(s & 0xffffff)
	}
	if s >= KP0 && s <= KP0+9 {
		return rune(s - KP0 + '0')
	}
	switch s {
	case 0xffaa:
		return '*'
	case 0xffab:
		return '+'
	case 0xffac:
		return ','
	case 0xffad:
		return '-'
	case 0xffae:
		return '.'
	case 0xffaf:
		return '/'
	case 0xffbd:
		return '='
	case 0xff80:
		return ' '
	}
	if s >= 0xfe50 && s < 0xfe90 { // dead
		return 0
	}
	_, runes := symbols()
	return runes[s]
}

// KP0 is the 0 of the number pad.
const KP0 = 0xffb0

func keypad(s Sym) bool { return s >= 0xffaa && s <= 0xffbd }

func (e *key) level(m Mods) int {
	n := len(e.syms)
	at := func(i int) Sym {
		if i < n {
			return e.syms[i]
		}
		return 0
	}
	if n == 1 {
		return 0
	}
	if e.kind == "CTRL+ALT" {
		if m&(Ctrl|Alt) == Ctrl|Alt && n > 4 {
			return 4
		}
		return 0
	}
	shift := m&Shift != 0
	if n == 2 && keypad(at(1)) && !keypad(at(0)) || e.kind == "KEYPAD" || strings.Contains(e.kind, "KEYPAD") {
		if shift != (m&Num != 0) {
			return 1
		}
		return 0
	}
	base := 0
	if m&AltGr != 0 && n > 2 {
		base = 2
	}
	if m&Caps != 0 {
		if l, u := at(base).Rune(), at(base+1).Rune(); l != u && unicode.ToUpper(l) == u {
			shift = !shift
		}
	}
	if shift && base+1 < n {
		return base + 1
	}
	return base
}

// Sym returns what a key means with modifiers, or 0.
func (k *Keymap) Sym(code int, m Mods) Sym {
	e, ok := k.keys[code]
	if !ok {
		return 0
	}
	s := e.syms[e.level(m)]
	// Caps Lock is for all letters, also of keys with two different ones.
	if r := s.Rune(); m&Caps != 0 && m&Shift == 0 && unicode.IsLower(r) {
		if u := unicode.ToUpper(r); u != r {
			return SymOf(u)
		}
	}
	return s
}

// Find returns the key with a symbol, and the modifiers that it needs.
func (k *Keymap) Find(s Sym) (code int, m Mods, ok bool) {
	r := s.Rune()
	best := 1 << 30
	for c, e := range k.keys {
		for i, v := range e.syms {
			if i > 3 || v == 0 || v != s && (r == 0 || v.Rune() != r || keypad(v) != keypad(s)) {
				continue
			}
			mods := [4]Mods{0, Shift, AltGr, AltGr | Shift}[i]
			if keypad(v) && i == 1 {
				mods = Num
			}
			// The same symbol is also at keys that no keyboard has.
			if cost := i<<16 | c; cost < best {
				best, code, m, ok = cost, c, mods, true
			}
		}
	}
	return
}

// Modifier returns what a key does while it is held, and whether it switches
// something on and off instead.
func (k *Keymap) Modifier(code int) (m Mods, lock bool) {
	e, ok := k.keys[code]
	if !ok {
		return 0, false
	}
	switch e.syms[0] {
	case 0xffe1, 0xffe2:
		return Shift, false
	case 0xffe3, 0xffe4:
		return Ctrl, false
	case 0xffe5:
		return Caps, true
	case 0xffe7, 0xffe8, 0xffe9, 0xffea:
		return Alt, false
	case 0xffeb, 0xffec, 0xffed, 0xffee:
		return Super, false
	case 0xff7f:
		return Num, true
	case 0xfe03, 0xff7e:
		return AltGr, false
	case 0xfe11:
		return Level5, false
	}
	return 0, false
}

// State follows the modifiers of a keyboard.
type State struct {
	Keymap *Keymap
	held   map[int]Mods
	Held   Mods // while a key is down
	Locked Mods
}

// Update takes a key and tells whether the modifiers changed.
func (s *State) Update(code int, down bool) bool {
	m, lock := s.Keymap.Modifier(code)
	if m == 0 {
		return false
	}
	if s.held == nil {
		s.held = map[int]Mods{}
	}
	old, oldLock := s.Held, s.Locked
	if down {
		if _, ok := s.held[code]; !ok && lock {
			s.Locked ^= m
		}
		s.held[code] = m
	} else {
		delete(s.held, code)
	}
	s.Held = 0
	for _, m := range s.held {
		s.Held |= m
	}
	return s.Held != old || s.Locked != oldLock
}

// Mods returns the modifiers in effect.
func (s *State) Mods() Mods { return s.Held | s.Locked }
