package keymap

import "testing"

func TestLayouts(t *testing.T) {
	for _, l := range []string{"us", "gb", "de", "ch", "fr"} {
		if _, err := Load(l); err != nil {
			t.Error(err)
		}
	}
	ch, _ := Load("ch")
	for _, c := range []struct {
		code int
		mods Mods
		want string
	}{
		{21, 0, "z"}, {44, Shift, "Y"}, {3, AltGr, "@"}, {26, 0, "ü"}, {26, Caps, "Ü"},
		{30, Caps, "A"}, {30, Caps | Shift, "a"}, {13, 0, "Dead"}, {28, 0, "Enter"},
		{71, 0, "Home"}, {71, Num, "7"}, {71, Num | Shift, "Home"}, {59, 0, "F1"}, {88, 0, "F12"}, {18, AltGr, "€"},
		{103, Shift, "ArrowUp"}, {59, Ctrl | Alt, "Unidentified"},
	} {
		if got := ch.Sym(c.code, c.mods).Name(); got != c.want {
			t.Errorf("key %d with %x: %q, want %q", c.code, c.mods, got, c.want)
		}
	}
	for _, r := range "aZ@{}#\\é€/0" {
		code, mods, ok := ch.Find(SymOf(r))
		if !ok || ch.Sym(code, mods).Rune() != r {
			t.Errorf("%c: key %d with %x", r, code, mods)
		}
	}
	if s := Compose(0x302, 'e'); s != "ê" {
		t.Error(s)
	}
	if s := Compose(0x302, ' '); s != "^" {
		t.Error(s)
	}
}

func TestState(t *testing.T) {
	us, _ := Load("us")
	s := State{Keymap: us}
	s.Update(KeyLeftShift, true)
	if s.Mods() != Shift {
		t.Error(s.Mods())
	}
	s.Update(KeyLeftShift, false)
	s.Update(KeyCapsLock, true)
	s.Update(KeyCapsLock, false)
	if s.Mods() != Caps {
		t.Error(s.Mods())
	}
	if m, _ := us.Modifier(KeyRightAlt); m != Alt {
		t.Error(m)
	}
}
