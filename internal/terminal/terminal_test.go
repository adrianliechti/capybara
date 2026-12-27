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
			row = append(row, c.Glyph())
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
		{"utf-8", "a\xc3\xa4b", "a?b", 0, 3},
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
		if c.Glyph() != ch || c.Foreground() != ink || c.Background() != paper {
			t.Fatalf("at %d,%d got %q %d/%d, want %q %d/%d", row, col, c.Glyph(), c.Foreground(), c.Background(), ch, ink, paper)
		}
	}
	s.Init(8, 2)
	write("\x1b[1;33;40m#\x1b[39mA\x1b[32;49mB\x1b[mC")
	check(0, 0, '#', 4, 1)
	check(0, 1, 'A', 0, 1)
	check(0, 2, 'B', 3, 0)
	check(0, 3, 'C', 0, 0)
	// Unsupported extended colors must not turn RGB components into SGR.
	write("\x1b[31m\x1b[38;2;0;34;47mR\x1b[48;5;32mS\x1b[0mT")
	check(0, 4, 'R', 2, 0)
	check(0, 5, 'S', 2, 0)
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
	const bytes = "\x1b\x1b[[]012349;;?ABCDGHJKPX@dfmsuc78(\\\x07\r\n\b\tab\xc3"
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
				if inside := i < s.Rows && j < s.Columns; inside && (c.Glyph() < ' ' || c.Glyph() > 126 || c.Foreground() > 8 || c.Background() > 8) || !inside && c != 0 {
					t.Fatalf("%#x at %d,%d", c, i, j)
				}
			}
		}
	}
}
