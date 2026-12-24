package terminal

import (
	"math/rand"
	"strings"
	"testing"
)

func show(s *Screen) string {
	var lines []string
	for i := range s.Rows {
		lines = append(lines, strings.TrimRight(string(s.Cells[i][:s.Columns]), " "))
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

// No output may write outside of the grid, whatever a guest prints.
func TestAnyOutput(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	const bytes = "\x1b\x1b[[]0129;;?ABCDGHJKPX@dfsuc78(\\\x07\r\n\b\tab\xc3"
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
				if inside := i < s.Rows && j < s.Columns; inside && (c < ' ' || c > 126) || !inside && c != 0 {
					t.Fatalf("%q at %d,%d", c, i, j)
				}
			}
		}
	}
}
