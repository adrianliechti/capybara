package usb

// Keyboard consumes eight-byte HID boot reports. Byte 0 contains modifiers,
// byte 1 is reserved and bytes 2 through 7 contain the currently held keys.
// The shell accepts ASCII and ANSI arrow sequences on its serial input too.
type Keyboard struct {
	held         [6]byte
	mods, repeat byte
	caps         bool
	next         uint32
}

func contains(keys []byte, code byte) bool {
	for _, k := range keys {
		if k == code {
			return true
		}
	}
	return false
}

// Report emits only new presses. A rollover report does not release any
// keys, but cancels repetition until the keyboard reports a valid state.
func (k *Keyboard) Report(data []byte, now uint32, feed func(byte)) {
	if len(data) != 8 {
		return
	}
	keys := data[2:]
	for _, key := range keys {
		if key > 0 && key < 4 {
			k.repeat = 0
			return
		}
	}
	k.mods = data[0]
	if !contains(keys, k.repeat) {
		k.repeat = 0
	}
	for i, key := range keys {
		if key == 0 || contains(k.held[:], key) || contains(keys[:i], key) {
			continue
		}
		if key == 57 {
			k.caps = !k.caps
			continue
		}
		if k.press(key, feed) {
			k.repeat, k.next = key, now+450
		}
	}
	copy(k.held[:], keys)
}

func (k *Keyboard) Repeat(now uint32, feed func(byte)) {
	if k.repeat != 0 && int32(now-k.next) >= 0 {
		k.press(k.repeat, feed)
		k.next = now + 45
	}
}

// Use US key positions. Ignore Alt and GUI combinations and translate
// control letters directly to their ASCII control codes.
func (k *Keyboard) press(key byte, feed func(byte)) bool {
	if k.mods&0xcc != 0 {
		return false
	}
	shift := k.mods&0x22 != 0
	if k.mods&0x11 != 0 {
		if key == 6 || key == 24 { // Ctrl-C and Ctrl-U
			feed(key - 3)
		}
		return false
	}
	switch {
	case key >= 4 && key <= 29:
		c := byte('a') + key - 4
		if shift != k.caps {
			c -= 'a' - 'A'
		}
		feed(c)
	case key >= 30 && key <= 56:
		const plain = "1234567890\r\x03\b\x00 -=[]\\#;'\x60,./"
		const upper = "!@#$%^&*()\r\x03\b\x00 _+{}|~:\"~<>?"
		c := plain[key-30]
		if shift {
			c = upper[key-30]
		}
		if c != 0 {
			feed(c)
		}
		return c >= ' ' || c == '\b'
	case key == 81 || key == 82:
		feed(27)
		feed('[')
		feed("BA"[key-81]) // up 'A', down 'B'
		return false
	case key == 76:
		feed(127)
	case key >= 84 && key <= 99:
		c := "/*-+\r1234567890."[key-84]
		feed(c)
		return c != '\r'
	case key == 100:
		if shift {
			feed('|')
		} else {
			feed('\\')
		}
	default:
		return false
	}
	return true
}
