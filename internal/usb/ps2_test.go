package usb

import "testing"

func TestPS2(t *testing.T) {
	for _, test := range []struct{ name, layout, codes, want string }{
		{"text", "us", "\x23\xa3\x17\x97\x39\xb9\x02\x82\x1c\x9c", "hi 1\r"},
		{"shift", "us", "\x2a\x1e\x9e\x02\x82\xaa\x1e\x9e\x36\x35\xb5\xb6", "A!a?"},
		{"held keys", "us", "\x1e\x1e\x1e\x30\x9e\xb0", "ab"},
		{"control", "us", "\x1d\x2e\xae\x9d\xe0\x1d\x2e\xae\xe0\x9d\x2e\xae", "\x03\x03c"},
		{"arrows", "us", "\xe0\x48\xe0\xc8\xe0\x50\xe0\xd0\xe0\x4b\xe0\xcb\xe0\x4d\xe0\xcd", "\x1b[A\x1b[B\x1b[D\x1b[C"},
		{"arrow with false shift", "us", "\xe0\x2a\xe0\x48\xe0\xc8\xe0\xaa\x1e\x9e", "\x1b[Aa"},
		{"keypad", "us", "\x47\xc7\x52\xd2\xe0\x35\xe0\xb5\xe0\x1c\xe0\x9c", "70/\r"},
		{"pause", "us", "\xe1\x1d\x45\xe1\x9d\xc5\x1e\x9e", "a"},
		{"caps", "us", "\x3a\xba\x1e\x9e\x3a\xba\x1e\x9e", "Aa"},
		{"swiss", "ch", "\x15\x95\x2c\xac\xe0\x38\x03\x83\xe0\xb8", "zy@"},
		{"unknown", "us", "\xfa\xfe\x7f\xff\x00\x80\x1e\x9e", "a"},
		{"many", "us", "\x1e\x30\x2e\x20\x12\x21\x22\x9e\xb0\xae\xa0\x92\xa1\xa2\x22\xa2", "abcdefg"},
	} {
		var b Bus
		if !b.SetLayout([]byte(test.layout)) {
			t.Fatal(test.layout)
		}
		var got []byte
		for i := range len(test.codes) {
			b.PS2.Code(test.codes[i], 0, func(c byte) { got = append(got, c) })
		}
		if string(got) != test.want {
			t.Errorf("%s: %q instead of %q", test.name, got, test.want)
		}
	}
	var f PS2
	for i, want := range []byte{2, 0, 0, 0, 0, 0, 12} { // F2 held and released, Shift and F2, F12
		if got := f.Code("\x3c\x3c\xbc\x2a\x3c\xaa\x58"[i], 0, func(byte) { t.Error("a function key is no text") }); got != want {
			t.Errorf("code %d is F%d instead of F%d", i, got, want)
		}
	}
	var p PS2
	n := 0
	count := func(byte) { n++ }
	p.Code(0x1e, 100, count)
	p.Repeat(549, count)
	p.Repeat(550, count)
	p.Code(0x9e, 560, count)
	p.Repeat(2000, count)
	if n != 2 || p.Presses != 1 {
		t.Errorf("%d characters of %d presses", n, p.Presses)
	}
}
