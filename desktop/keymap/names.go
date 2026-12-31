package keymap

import "golang.org/x/text/unicode/norm"

// Numbers of keys in linux/input-event-codes.h that programs use directly.
const (
	KeyEsc       = 1
	KeyBackspace = 14
	KeyTab       = 15
	KeyQ         = 16
	KeyEnter     = 28
	KeyLeftCtrl  = 29
	KeyLeftShift = 42
	KeyLeftAlt   = 56
	KeySpace     = 57
	KeyCapsLock  = 58
	KeyF1        = 59
	KeyF4        = 62
	KeyNumLock   = 69
	KeyKPEnter   = 96
	KeyRightAlt  = 100
	KeyHome      = 102
	KeyUp        = 103
	KeyPageUp    = 104
	KeyLeft      = 105
	KeyRight     = 106
	KeyEnd       = 107
	KeyDown      = 108
	KeyPageDown  = 109
	KeyDelete    = 111
	KeyLeftMeta  = 125
	KeyRightMeta = 126

	ButtonLeft   = 0x110
	ButtonRight  = 0x111
	ButtonMiddle = 0x112
)

var codes = func() map[int]string {
	m := map[int]string{
		1: "Escape", 12: "Minus", 13: "Equal", 14: "Backspace", 15: "Tab",
		26: "BracketLeft", 27: "BracketRight", 28: "Enter", 29: "ControlLeft",
		39: "Semicolon", 40: "Quote", 41: "Backquote", 42: "ShiftLeft", 43: "Backslash",
		51: "Comma", 52: "Period", 53: "Slash", 54: "ShiftRight", 55: "NumpadMultiply",
		56: "AltLeft", 57: "Space", 58: "CapsLock", 69: "NumLock", 70: "ScrollLock",
		71: "Numpad7", 72: "Numpad8", 73: "Numpad9", 74: "NumpadSubtract",
		75: "Numpad4", 76: "Numpad5", 77: "Numpad6", 78: "NumpadAdd",
		79: "Numpad1", 80: "Numpad2", 81: "Numpad3", 82: "Numpad0", 83: "NumpadDecimal",
		86: "IntlBackslash", 87: "F11", 88: "F12", 89: "IntlRo", 92: "Convert", 94: "NonConvert",
		93: "KanaMode", 96: "NumpadEnter", 97: "ControlRight", 98: "NumpadDivide",
		99: "PrintScreen", 100: "AltRight", 102: "Home", 103: "ArrowUp", 104: "PageUp",
		105: "ArrowLeft", 106: "ArrowRight", 107: "End", 108: "ArrowDown", 109: "PageDown",
		110: "Insert", 111: "Delete", 113: "AudioVolumeMute", 114: "AudioVolumeDown",
		115: "AudioVolumeUp", 116: "Power", 117: "NumpadEqual", 119: "Pause", 121: "NumpadComma",
		124: "IntlYen", 125: "MetaLeft", 126: "MetaRight", 127: "ContextMenu",
	}
	row := func(from int, names string) {
		for i, c := range names {
			m[from+i] = "Key" + string(c)
		}
	}
	row(16, "QWERTYUIOP")
	row(30, "ASDFGHJKL")
	row(44, "ZXCVBNM")
	for i := range 10 {
		m[2+i] = "Digit" + string(rune('0'+(i+1)%10))
		m[59+i] = "F" + map[bool]string{true: "10", false: string(rune('1' + i))}[i == 9]
	}
	return m
}()

// Code returns the web's name of the place of a key, for example "KeyA".
func Code(code int) string { return codes[code] }

var named = map[Sym]string{
	0xff08: "Backspace", 0xff09: "Tab", 0xfe20: "Tab", 0xff0b: "Clear", 0xff0d: "Enter", 0xff8d: "Enter",
	0xff13: "Pause", 0xff14: "ScrollLock", 0xff1b: "Escape", 0xffff: "Delete", 0xff9f: "Delete",
	0xff50: "Home", 0xff95: "Home", 0xff51: "ArrowLeft", 0xff96: "ArrowLeft", 0xff52: "ArrowUp", 0xff97: "ArrowUp",
	0xff53: "ArrowRight", 0xff98: "ArrowRight", 0xff54: "ArrowDown", 0xff99: "ArrowDown",
	0xff55: "PageUp", 0xff9a: "PageUp", 0xff56: "PageDown", 0xff9b: "PageDown", 0xff57: "End", 0xff9c: "End",
	0xff63: "Insert", 0xff9e: "Insert", 0xff9d: "Clear", 0xff61: "PrintScreen", 0xff67: "ContextMenu",
	0xffe1: "Shift", 0xffe2: "Shift", 0xffe3: "Control", 0xffe4: "Control", 0xffe5: "CapsLock",
	0xffe7: "Meta", 0xffe8: "Meta", 0xffe9: "Alt", 0xffea: "Alt", 0xffeb: "Meta", 0xffec: "Meta",
	0xff7f: "NumLock", 0xfe03: "AltGraph", 0xff7e: "AltGraph",
}

// Name returns the web's name of what a key means: "a", "Enter" or "Dead".
func (s Sym) Name() string {
	if n, ok := named[s]; ok {
		return n
	}
	if s >= 0xffbe && s < 0xffbe+24 {
		n := int(s-0xffbe) + 1
		if n < 10 {
			return "F" + string(rune('0'+n))
		}
		return "F" + string(rune('0'+n/10)) + string(rune('0'+n%10))
	}
	if r := s.Rune(); r != 0 {
		return string(r)
	}
	if s.Dead() != 0 {
		return "Dead"
	}
	return "Unidentified"
}

// Dead returns the combining character of a key that waits for a letter.
func (s Sym) Dead() rune {
	switch s {
	case 0xfe50:
		return 0x300 // grave
	case 0xfe51:
		return 0x301
	case 0xfe52:
		return 0x302
	case 0xfe53:
		return 0x303
	case 0xfe54:
		return 0x304
	case 0xfe55:
		return 0x306
	case 0xfe56:
		return 0x307
	case 0xfe57:
		return 0x308
	case 0xfe58:
		return 0x30a
	case 0xfe59:
		return 0x30b
	case 0xfe5a:
		return 0x30c
	case 0xfe5b:
		return 0x327
	case 0xfe5c:
		return 0x328
	case 0xfe60:
		return 0x323
	}
	return 0
}

var alone = map[rune]string{
	0x300: "`", 0x301: "´", 0x302: "^", 0x303: "~", 0x304: "¯", 0x306: "˘", 0x307: "˙",
	0x308: "¨", 0x30a: "°", 0x30b: "˝", 0x30c: "ˇ", 0x327: "¸", 0x328: "˛", 0x323: ".",
}

// Compose puts a dead key and the next character together.
func Compose(dead, r rune) string {
	if r == ' ' {
		return alone[dead]
	}
	if s := []rune(norm.NFC.String(string([]rune{r, dead}))); len(s) == 1 {
		return string(s)
	}
	return alone[dead] + string(r)
}
