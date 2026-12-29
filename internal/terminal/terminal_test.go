package terminal

import (
	"math/rand"
	"strings"
	"testing"
)

func show(s *Screen) string {
	var lines []string
	for i := range s.Rows {
		var row []byte
		for _, c := range s.Cells[i][:s.Columns] {
			row = append(row, byte(min(c.Glyph(), 0x7f)))
		}
		lines = append(lines, strings.TrimRight(string(row), " "))
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

func TestScreen(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		row, column    int
	}{
		{"lines", "one\r\ntwo", "one\ntwo", 1, 3},
		{"scroll", "1\r\n2\r\n3\r\n4\r\n5", "2\n3\n4\n5", 3, 1},
		{"wrap", "abcdefghijkl", "abcdefghij\nkl", 1, 2},
		{"full line", "abcdefghij\r\nk", "abcdefghij\nk", 1, 1},
		{"backspace", "ab\b \b", "a", 0, 1},
		{"tab", "a\tb", "a       b", 0, 9},
		{"clear", "text\x1b[2J\x1b[Hnew", "new", 0, 3},
		{"position", "\x1b[2;3Hx\x1b[Ay", "   y\n  x", 0, 4},
		{"end of line", "abcdef\x1b[3D\x1b[K", "abc", 0, 3},
		{"below", "a\r\nb\r\nc\x1b[2;1H\x1b[J", "a", 1, 0},
		{"delete", "abcdef\r\x1b[2P", "cdef", 0, 0},
		{"insert", "abc\r\x1b[2@", "  abc", 0, 0},
		{"colors", "\x1b[1;32mgreen\x1b[0m", "green", 0, 5},
		{"modes", "\x1b[?2004h$ \x1b[?25l", "$", 0, 2},
		{"title", "\x1b]0;root@host\x07$", "$", 0, 1},
		{"utf-8", "a\xc3\xa4b", "a\x7fb", 0, 3},
		{"broken utf-8", "a\xffb\xe2\x94c\x80", "a?bc", 0, 4},
		{"interrupted utf-8", "a\xe2\x94\r\nb\x80c", "a\nbc", 1, 2},
		{"emoji", "a\U0001f600b", "a? b", 0, 4},
		{"combining", "e\u0301\u200bx", "ex", 0, 2},
		{"second screen", "ab\x1b[?1049h\x1b[Hcd\x1b[?1049l", "ab", 0, 2},
		{"in the second screen", "ab\x1b[?1049h\x1b[Hc", "c", 0, 1},
		{"malformed utf-8", "a\xe0\x80\x80\xed\xa0\x80\xf4\x90\x80\x80b", "a???b", 0, 5},
		{"interrupted csi", "ab\x1b[2;3\x1b[Hx", "xb", 0, 1},
		{"title with backslash", "a\x1b]0;C:\\temp\x1b\\b", "ab", 0, 2},
		{"alternate home", "ab\x1b[?1049hx", "x", 0, 1},
		{"restore wrap", "0123456789\x1b[?1049hAB\x1b[?1049lx", "0123456789\nx", 1, 1},
		{"save", "ab\x1b7cd\x1b8x", "abxd", 0, 3},
	} {
		s := new(Screen)
		s.Init(10, 4)
		s.Changed = false
		for _, c := range []byte(tc.in) {
			s.Put(c)
		}
		if got := show(s); got != tc.want || s.Row != tc.row || s.Column != tc.column || !s.Changed {
			t.Errorf("%s: %q at %d,%d, want %q at %d,%d", tc.name, got, s.Row, s.Column, tc.want, tc.row, tc.column)
		}
	}
}

func TestColors(t *testing.T) {
	var s Screen
	write := func(text string) {
		for i := range len(text) {
			s.Put(text[i])
		}
	}
	check := func(row, col int, ch byte, ink, paper int) {
		t.Helper()
		c := s.Cells[row][col]
		if c.Glyph() != int(ch) || c.Foreground() != ink || c.Background() != paper {
			t.Fatalf("at %d,%d got %q %d/%d, want %q %d/%d", row, col, rune(c.Glyph()), c.Foreground(), c.Background(), ch, ink, paper)
		}
	}
	s.Init(8, 2)
	write("\x1b[1;33;40m#\x1b[39mA\x1b[32;49mB\x1b[mC")
	check(0, 0, '#', 4, 1)
	check(0, 1, 'A', 0, 1)
	check(0, 2, 'B', 3, 0)
	check(0, 3, 'C', 0, 0)
	write("\x1b[?1049h\x1b[41mhidden\x1b[?1049lX\b")
	check(0, 4, 'X', 0, 0)
	// Extended colors must not turn RGB components into SGR.
	write("\x1b[31m\x1b[38;2;0;34;47mR\x1b[48;5;32mS\x1b[0mT")
	check(0, 4, 'R', 1+nearest(0, 34, 47), 0)
	check(0, 5, 'S', 1+nearest(0, 34, 47), 33)
	check(0, 6, 'T', 0, 0)

	write("\r\n\x1b[30;43mAB\r\x1b[44m\x1b[@")
	check(1, 0, ' ', 0, 5)
	check(1, 1, 'A', 1, 4)
	write("\x1b[P\x1b[C\x1b[K\r\n")
	check(0, 0, 'A', 1, 4)
	check(0, 1, ' ', 0, 5)
	check(1, 0, ' ', 0, 5)
	write("\x1b[39;49m\x1b[2J")
	check(0, 0, ' ', 0, 0)
}

// No output may write outside of the grid, whatever a guest prints.
func TestAnyOutput(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	const bytes = "\x1b\x1b[[]012349;;?ABCDGHJKPX@dfmsuc78(\\\x07\r\n\b\tab\xc3\xa4\xe2\x94\x82hl49"
	for _, size := range [][2]int{{1, 1}, {10, 4}, {1000, 1000}} {
		s := new(Screen)
		s.Init(size[0], size[1])
		for range 300000 {
			s.Put(bytes[r.Intn(len(bytes))])
			if s.Row < 0 || s.Row >= s.Rows || s.Column < 0 || s.Column >= s.Columns {
				t.Fatalf("cursor at %d,%d", s.Row, s.Column)
			}
		}
		for i := range s.Cells {
			for j, c := range s.Cells[i] {
				if inside := i < s.Rows && j < s.Columns; inside && (c.Glyph() < ' ' || c.Glyph() >= symbols+len(symbolRunes) || c.Foreground() > 256 || c.Background() > 256 || c&Cursor != 0) || !inside && c != 0 {
					t.Fatalf("%#x at %d,%d", c, i, j)
				}
			}
		}
	}
}

func TestGlyphs(t *testing.T) {
	if len(symbolColumns) != 5*len(symbolRunes) {
		t.Fatalf("%d columns for %d symbols", len(symbolColumns), len(symbolRunes))
	}
	art := func(r rune) string {
		glyph, _ := find(r)
		base, b := Draw(glyph)
		if base != ' ' {
			t.Errorf("%c is drawn over %q", r, base)
		}
		out := ""
		for _, row := range b {
			for x := range CellWidth {
				out += string(".#"[row>>x&1])
			}
			out += "\n"
		}
		return out
	}
	// Common symbols in terminal interfaces should be distinguishable.
	seen := map[string]rune{}
	for _, r := range "«·»•…›↑→↓⎇─│┃└┼═║╔╗╚╝▁▂▃▄▅▆▇█▌■□○◌●✓✔✕❯⠁⠂⠄⠇⠈⠋⠏⠐⠙⠠⠦⠧⠴⠸⠹⠼⡀⢀" {
		a := art(r)
		if !strings.Contains(a, "#") {
			t.Errorf("%c is empty", r)
		}
		if other, ok := seen[a]; ok {
			t.Errorf("%c looks like %c", r, other)
		}
		seen[a] = r
	}
	if got, want := art('└'), "..#...\n..#...\n..#...\n..#...\n..####\n......\n......\n......\n......\n......\n"; got != want {
		t.Errorf("corner:\n%s", got)
	}
	// Neighbors touch.
	if a := art('─'); !strings.Contains(a, "######") {
		t.Errorf("line:\n%s", a)
	}
	for _, tc := range []struct {
		r    rune
		base byte
	}{{'ä', 'a'}, {'Ö', 'O'}, {'é', 'e'}, {'ç', 'c'}, {'ÿ', 'y'}} {
		glyph, _ := find(tc.r)
		if base, b := Draw(glyph); base != tc.base || b == (Bitmap{}) {
			t.Errorf("%c: %q %v", tc.r, base, b)
		}
	}
	for glyph := range 1024 {
		Draw(glyph)
	}
}

func TestPalette(t *testing.T) {
	for n := 16; n < 256; n++ {
		c := RGB(n)
		if got := nearest(int(c>>16), int(c>>8&255), int(c&255)); RGB(got) != c {
			t.Errorf("color %d %06x became %d %06x", n, c, got, RGB(got))
		}
	}
	var s Screen
	s.Init(4, 1)
	for _, c := range []byte("\x1b[7mA\x1b[27;97mB\x1b[?25l") {
		s.Put(c)
	}
	if !s.Cells[0][0].Reversed() || s.Cells[0][1].Reversed() || s.Cells[0][1].Foreground() != 16 || !s.Hidden {
		t.Errorf("%#x %#x %t", s.Cells[0][0], s.Cells[0][1], s.Hidden)
	}
}

func TestFocus(t *testing.T) {
	var s Screen
	s.Init(10, 2)
	for text, want := range map[string]bool{"\x1b[?1004h": true, "\x1b[?1004l": false} {
		for i := range len(text) {
			s.Put(text[i])
		}
		if s.Focus != want {
			t.Errorf("%q: %v", text, s.Focus)
		}
	}
}
