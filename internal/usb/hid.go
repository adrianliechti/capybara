package usb

// Keyboard tracks usages across reports. A boot keyboard has six slots,
// while the Bolt keyboard bitmap can represent 112 simultaneous usages.
type Keyboard struct {
	// Changed learns of every key, by its usage. It returns true if the key is
	// not for the console.
	Changed      func(key byte, down bool) bool
	held         [112]byte
	count        int
	mods, repeat byte
	function     byte
	caps         bool
	next         uint32
	layout       int
}

func contains(keys []byte, code byte) bool {
	for _, k := range keys {
		if k == code {
			return true
		}
	}
	return false
}

// Report consumes the standard eight-byte boot keyboard prefix. Byte 0
// contains modifiers, byte 1 is reserved, and bytes 2..7 list held keys.
func (k *Keyboard) Report(data []byte, now uint32, feed func(byte)) int {
	if len(data) < 8 {
		return 0
	}
	keys := data[2:8]
	for _, key := range keys {
		if key > 0 && key < 4 {
			// Rollover cancels repeat but does not release keys.
			k.repeat = 0
			return 0
		}
	}
	return k.update(data[0], keys, now, feed)
}

// The 046d:c548 keyboard interface has no report ID. Byte 0 is the
// modifier bitmap. Bytes 1..14 encode usages 0x04..0x73, least significant
// bit first. The last byte holds international and language keys.
func (k *Keyboard) boltReport(data []byte, now uint32, feed func(byte)) int {
	if len(data) != 16 {
		return 0
	}
	var keys [112]byte
	n := 0
	for i, bits := range data[1:15] {
		for key := byte(4 + 8*i); bits != 0; key++ {
			if bits&1 != 0 {
				keys[n] = key
				n++
			}
			bits >>= 1
		}
	}
	return k.update(data[0], keys[:n], now, feed)
}

// tell passes on what has changed, first of all what other keys depend on.
func (k *Keyboard) tell(mods byte, keys []byte) (taken bool) {
	if k.Changed == nil {
		return false
	}
	for i := range byte(8) {
		if bit := byte(1) << i; (k.mods^mods)&bit != 0 && k.Changed(0xe0+i, mods&bit != 0) {
			taken = true
		}
	}
	for _, key := range k.held[:k.count] {
		if key != 0 && !contains(keys, key) && k.Changed(key, false) {
			taken = true
		}
	}
	for _, key := range keys {
		if key != 0 && !contains(k.held[:k.count], key) && k.Changed(key, true) {
			taken = true
		}
	}
	return taken
}

// reset forgets a keyboard that is gone.
func (k *Keyboard) reset() {
	k.tell(0, nil)
	*k = Keyboard{Changed: k.Changed, layout: k.layout}
}

func (k *Keyboard) update(mods byte, keys []byte, now uint32, feed func(byte)) int {
	taken := k.tell(mods, keys)
	k.mods = mods
	if !contains(keys, k.repeat) {
		k.repeat = 0
	}
	pressed := 0
	for i, key := range keys {
		if key == 0 || contains(k.held[:k.count], key) || contains(keys[:i], key) {
			continue
		}
		pressed++
		if taken {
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
	k.count = copy(k.held[:], keys)
	return pressed
}

func (k *Keyboard) Repeat(now uint32, feed func(byte)) {
	if k.repeat != 0 && int32(now-k.next) >= 0 {
		k.press(k.repeat, feed)
		k.next = now + 45
	}
}

// layout says what is on the keys that are not the same everywhere: 30 to 39,
// 45 to 56 and 100, which a US keyboard does not have. The characters are those
// of ISO 8859-1, and zero is none. A key that waits for the next one on other
// systems, such as ^ in German, gives its character at once.
type layout struct {
	name, title  string
	plain, shift string
	right        string // with the right Alt key
	extra        string // more of these, each after its key
	swapped      bool   // Y and Z
}

var layouts = [...]layout{
	{name: "us", title: "US",
		plain: "1234567890-=[]\\#;'`,./\\",
		shift: "!@#$%^&*()_+{}|~:\"~<>?|"},
	{name: "uk", title: "UK",
		plain: "1234567890-=[]##;'`,./\\",
		shift: "!\"\xa3$%^&*()_+{}~~:@\xac<>?|"},
	{name: "de", title: "German", swapped: true,
		plain: "1234567890\xdf\xb4\xfc+##\xf6\xe4^,.-<",
		shift: "!\"\xa7$%&/()=?`\xdc*''\xd6\xc4\xb0;:_>",
		right: "\x00\xb2\xb3\x00\x00\x00{[]}\\\x00\x00~\x00\x00\x00\x00\x00\x00\x00\x00|",
		extra: "\x14@\x10\xb5"},
	{name: "ch", title: "Swiss", swapped: true,
		plain: "1234567890'^\xfc\xa8$$\xf6\xe4\xa7,.-<",
		shift: "+\"*\xe7%&/()=?`\xe8!\xa3\xa3\xe9\xe0\xb0;:_>",
		right: "|@#\x00\x00\xac|\xa2\x00\x00\xb4~[]}}\x00{\x00\x00\x00\x00\\"},
}

// Watch has other parts of the system learn of every key, see Keyboard.
func (b *Bus) Watch(usb, ps2 func(key byte, down bool) bool) {
	b.keys.Changed, b.PS2.keys.Changed = usb, ps2
}

// Quiet ends the repetition of a key, when somebody else gets the keyboard.
func (b *Bus) Quiet() {
	b.keys.repeat, b.PS2.keys.repeat = 0, 0
}

// SetLayout chooses what the keys mean, by the name of a layout.
func (b *Bus) SetLayout(name []byte) bool {
	for i := range layouts {
		if layouts[i].name == string(name) {
			b.keys.layout, b.PS2.keys.layout = i, i
			return true
		}
	}
	return false
}

// Layout returns the title of the layout.
func (b *Bus) Layout() string { return layouts[b.keys.layout].title }

// char returns what is on a key, or zero.
func (k *Keyboard) char(key byte) byte {
	l := &layouts[k.layout]
	shift, right := k.mods&0x22 != 0, k.mods&0x40 != 0
	if right {
		for i := 0; i < len(l.extra); i += 2 {
			if l.extra[i] == key {
				return l.extra[i+1]
			}
		}
	}
	at := 0
	switch {
	case key >= 4 && key <= 29 && !right:
		c := byte('a') + key - 4
		if l.swapped && c >= 'y' {
			c ^= 'y' ^ 'z'
		}
		if shift != k.caps {
			c -= 'a' - 'A'
		}
		return c
	case key >= 30 && key <= 39:
		at = int(key) - 30
	case key >= 45 && key <= 56:
		at = int(key) - 35
	case key == 100:
		at = 22
	case key == 44:
		return ' '
	default:
		return 0
	}
	switch {
	case right && at < len(l.right):
		return l.right[at]
	case right:
		return 0
	case shift:
		return l.shift[at]
	}
	c := l.plain[at]
	if k.caps && c >= 0xe0 {
		c -= 0x20 // a letter with dots
	}
	return c
}

// press ignores the left Alt key and GUI keys. Control and a letter are the
// ASCII control code.
func (k *Keyboard) press(key byte, feed func(byte)) bool {
	if k.mods&0x8c != 0 {
		return false
	}
	if k.mods&0x11 != 0 {
		if c := k.char(key) | 0x20; key <= 29 && c >= 'a' && c <= 'z' {
			feed(c & 0x1f)
		} else if key == 48 {
			feed(29) // Ctrl-], wherever the bracket is
		}
		return false
	}
	if c := k.char(key); c >= 0x80 { // UTF-8
		feed(0xc0 | c>>6)
		feed(0x80 | c&0x3f)
		return true
	} else if c != 0 {
		feed(c)
		return true
	}
	switch {
	case key == 40:
		feed('\r')
	case key == 41:
		feed(3)
	case key == 42:
		feed('\b')
		return true
	case key == 43:
		feed('\t')
	case key >= 58 && key <= 69 && k.mods == 0:
		k.function = key - 57 // F1 through F12, never repeat
	case key >= 79 && key <= 82: // right, left, down and up
		feed(27)
		feed('[')
		feed("CDBA"[key-79])
	case key == 76:
		feed(127)
		return true
	case key >= 84 && key <= 99:
		c := "/*-+\r1234567890."[key-84]
		feed(c)
		return c != '\r'
	}
	return false
}
