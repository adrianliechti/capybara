package health

import "testing"

// A hand holds the button or not, while somebody looks every 10 ms.
type hand struct {
	b   Button
	now uint64
}

func (h *hand) hold(down bool, ms uint64) (presses int) {
	for end := h.now + ms; h.now < end; h.now += 10 {
		if h.b.Look(down, h.now) {
			presses++
		}
	}
	return presses
}

func TestButton(t *testing.T) {
	h := hand{now: 20000}
	check := func(what string, down bool, ms uint64, want int) {
		t.Helper()
		if got := h.hold(down, ms); got != want {
			t.Fatalf("%s: %d presses, expected %d", what, got, want)
		}
	}
	check("held since the start", true, 5000, 0)
	check("released", false, 1000, 0)
	check("impatient", true, 200, 0)
	check("released again", false, 2900, 0)
	check("still too early", true, 200, 0)
	check("quiet", false, 3100, 0)
	for range 5 {
		check("bounce", true, 20, 0)
		check("bounce", false, 20, 0)
	}
	check("noise", false, 1000, 0)
	check("pressed", true, 100, 0)
	for range 3 {
		check("bounce at the end", false, 10, 0)
		check("bounce at the end", true, 10, 0)
	}
	check("press", false, 1000, 1)
	check("second", true, 100, 0)
	check("second press", false, 100, 1)
	check("stuck", true, 60000, 0)
}

func TestButtonStuck(t *testing.T) {
	h := hand{}
	if h.hold(true, 60000)+h.hold(false, 1000) != 0 {
		t.Fatal("a press without a time without one")
	}
	// Long jobs of the kernel leave gaps between the looks.
	h = hand{now: 5}
	h.hold(false, 4000)
	h.hold(true, 100)
	h.now += 10000
	if h.b.Look(false, h.now) || !h.b.Look(false, h.now+4000) {
		t.Fatal("the press before a gap is lost")
	}
}

func TestTemperature(t *testing.T) {
	for _, c := range []struct {
		register    uint32
		zero, slope int
		milli       int
		good        bool
	}{
		{1<<16 | 727, 450000, 550, 50150, true},
		{1<<10 | 727, 450000, 550, 50150, true},
		{727, 450000, 550, 50150, false},
		{1<<16 | 740, 410040, 487, 49660, true},
		{1 << 16, 450000, 550, 450000, false},
		{0xffffffff, 450000, 550, -112650, false},
	} {
		if milli, good := Temperature(c.register, c.zero, c.slope); milli != c.milli || good != c.good {
			t.Errorf("%#x: %d %v, expected %d %v", c.register, milli, good, c.milli, c.good)
		}
	}
}

func TestFan(t *testing.T) {
	var f Fan
	for _, c := range []struct{ milli, speed int }{
		{20000, 0}, {49999, 0}, {50000, 75}, {45000, 75}, {44999, 0},
		{59999, 75}, {60000, 125}, {55000, 125}, {54999, 75},
		{67500, 175}, {62500, 175}, {62499, 125},
		{75000, 250}, {70000, 250}, {69999, 175}, {110000, 250},
		{30000, 0}, {90000, 250}, {-5000, 0},
	} {
		if got := f.Next(c.milli, true); got != c.speed {
			t.Fatalf("%d: %d, expected %d", c.milli, got, c.speed)
		}
	}
	if got := f.Next(20000, false); got != FullSpeed {
		t.Fatalf("no temperature: %d", got)
	}
	if got := f.Next(20000, true); got != 0 {
		t.Fatalf("a temperature again: %d", got)
	}
}

func TestWatch(t *testing.T) {
	const voltage, heat = 1 << Voltage, 1 << Heat
	var w Watch
	now := uint64(0)
	for i, c := range []struct {
		flags     uint32
		milli     int
		wait      uint64
		now, news uint32
		slow      bool
	}{
		{0, 40000, 2000, 0, 0, false},
		{0x50005, 40000, 2000, voltage, voltage, true},
		{0x50000, 40000, 2000, voltage, 0, true}, // since the last question
		{0x40000, 40000, 2000, 0, 0, true},       // it takes a moment to recover
		{0, 40000, 60000, 0, 0, false},
		{0x10000, 40000, 2000, voltage, 0, false},
		{0x60006, 82000, 2000, heat, heat, true},
		{0x80008, 81000, 2000, heat, 0, true},
		{0x50005, 82000, 2000, voltage | heat, 0, true},
		{0, 60000, 700000, 0, 0, false},
		{0x10000, 60000, 2000, voltage, voltage, false},
	} {
		now += c.wait
		if news := w.Take(c.flags, c.milli, true, now); news != c.news || w.Now != c.now || w.Slow != c.slow {
			t.Fatalf("%d: news %#x, now %#x, slow %v", i, news, w.Now, w.Slow)
		}
	}
	if w.Seen != voltage|heat {
		t.Fatalf("seen %#x", w.Seen)
	}
	w = Watch{}
	if w.Take(0x20002, 450000, false, now) != heat {
		t.Fatal("without a temperature, heat is the likely reason")
	}
	w = Watch{}
	if w.Take(0x50005, 450000, false, now) != voltage {
		t.Fatal("the reason is known without a temperature")
	}
}

func TestText(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range [][2]int{{Voltage, 4}, {Voltage, 5}, {Heat, 5}} {
		problem, advice := Text(c[0], c[1])
		if problem == "" || advice == "" || seen[advice] {
			t.Errorf("%v: %q, %q", c, problem, advice)
		}
		seen[advice] = true
	}
}
