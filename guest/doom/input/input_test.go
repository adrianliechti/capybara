package input

import (
	"testing"

	"github.com/adrianliechti/capybara/internal/display"
)

func (l *Local) tap(code uint16) {
	l.Event(display.Event{Kind: display.Key, Code: code, Value: 1})
	l.Event(display.Event{Kind: display.Key, Code: code})
}

func TestKeys(t *testing.T) {
	var l Local
	l.Event(display.Event{Kind: display.Key, Code: 26, Value: 1}) // W
	l.tap(44)                                                     // Space
	if got := l.Next(); got.Keys[0] != 'w' || got.Keys[1] != ' ' {
		t.Fatal(got)
	}
	if got := l.Next(); got.Keys[0] != 'w' || got.Keys[1] != 0 {
		t.Fatal(got)
	}
	l.Event(display.Event{Kind: display.Key, Code: 26})
	if got := l.Next(); got != (State{}) {
		t.Fatal(got)
	}
	// Fast direct typing still needs a release between the two Ds.
	for _, code := range []uint16{12, 7, 7, 20, 7} {
		l.tap(code)
	}
	for _, want := range []string{"id", "", "dq", "", "d", ""} {
		var expected State
		copy(expected.Keys[:], want)
		if got := l.Next(); got != expected {
			t.Fatalf("want %q, got %v", want, got)
		}
	}
}

func TestSharedModifier(t *testing.T) {
	var l Local
	for _, e := range []display.Event{
		{Kind: display.Key, Code: 225, Value: 1},
		{Kind: display.Key, Code: 229, Value: 1},
		{Kind: display.Key, Code: 225},
	} {
		l.Event(e)
		if got := l.Next(); got.Keys[0] != 182 || got.Keys[1] != 0 {
			t.Fatal(got)
		}
	}
	l.Event(display.Event{Kind: display.Key, Code: 229})
	if got := l.Next(); got != (State{}) {
		t.Fatal(got)
	}
}

func TestPrompt(t *testing.T) {
	var l Local
	for _, key := range []uint16{53, 12, 7, 14, 9, 5, 42, 4} { // backtick, idkfb, backspace, a
		l.tap(key)
	}
	if !l.Typing || l.Code != "idkfa" {
		t.Fatal(l.Typing, l.Code)
	}
	l.tap(40)
	var text State
	text.Text = 1
	copy(text.Keys[:], "idkfa")
	if got := l.Next(); l.Typing || got != text || l.Next() != (State{}) {
		t.Fatal(got)
	}
	l.tap(53)
	l.tap(4)
	l.tap(41)
	if l.Typing || l.Code != "" || l.Next() != (State{}) {
		t.Fatal("Escape left text behind")
	}
}

func TestPointer(t *testing.T) {
	var l Local
	l.Event(display.Event{Kind: display.Motion, Value: 20})
	l.Event(display.Event{Kind: display.Motion, Value: -25})
	l.Event(display.Event{Kind: display.Motion, Code: 1, Value: 42})
	l.Event(display.Event{Kind: display.Button, Value: 1})
	l.Event(display.Event{Kind: display.Button})
	l.Event(display.Event{Kind: display.Button, Code: 1, Value: 1})
	if s := l.Next(); s.Turn != -5 || s.Buttons != 3 {
		t.Fatal(s)
	}
	if s := l.Next(); s.Turn != 0 || s.Buttons != 2 {
		t.Fatal(s)
	}
	l.Event(display.Event{Kind: display.Key, Code: 225, Value: 1})
	l.Event(display.Event{Kind: display.Reset})
	if s := l.Next(); s != (State{}) {
		t.Fatal(s)
	}
}
