// Package terminal is the text of a display: a grid of characters that
// follows what a VT100 would do with the output of a shell. It understands
// UTF-8, the palette of 256 colors and a second screen for programs that take
// all of it, and scrolls as a whole. The kernel draws it.
package terminal

const (
	MaxColumns = 128
	MaxRows    = 64

	// Of a character, in dots of the font with the space around it.
	CellWidth  = 6
	CellHeight = 10
)

// A Cell keeps a character and its colors together when lines scroll or the
// editor shifts text. Color zero is the default, the others are one more than
// their number in the palette.
type Cell uint32

const (
	inkShift, paperShift = 10, 19
	inkMask              = Cell(0x1ff) << inkShift
	paperMask            = Cell(0x1ff) << paperShift
	reverse              = Cell(1) << 28

	// Cursor is for the owner of the display, no cell of a Screen has it.
	Cursor = Cell(1) << 31
)

func (c Cell) Glyph() int      { return int(c & 0x3ff) }
func (c Cell) Foreground() int { return int(c & inkMask >> inkShift) }
func (c Cell) Background() int { return int(c & paperMask >> paperShift) }
func (c Cell) Reversed() bool  { return c&reverse != 0 }

type cursor struct {
	Row, Column int
	style       Cell
	continues   bool // the next character starts a new line
}

type Screen struct {
	cursor
	Columns, Rows int
	Changed       bool // since the caller last cleared it
	Hidden        bool // the cursor
	Focus         bool // an application wants to hear when it is seen again

	Cells [MaxRows][MaxColumns]Cell
	saved cursor

	// The text that comes back when a program leaves the second screen.
	first                   [MaxRows][MaxColumns]Cell
	second                  bool
	firstCursor, firstSaved cursor

	char, minimum rune // a UTF-8 sequence and its shortest valid value
	missing       int

	state   byte
	private bool
	values  [16]int
	count   int
}

const (
	text = iota
	escape
	control       // after ESC [
	command       // a string for the terminal's owner, up to BEL or ESC \
	commandEscape // ESC in a command, possibly the start of its terminator
	skip          // one byte, e.g. of a character set
)

// Init clears a screen of the size that fits.
func (s *Screen) Init(columns, rows int) {
	*s = Screen{Columns: min(max(columns, 1), MaxColumns), Rows: min(max(rows, 1), MaxRows)}
	s.erase(0, 0, s.Rows-1, s.Columns-1)
}

// erase blanks all characters from one position to another.
func (s *Screen) erase(row, column, lastRow, lastColumn int) {
	for row < lastRow || row == lastRow && column <= lastColumn {
		s.Cells[row][column] = s.blank()
		if column++; column == s.Columns {
			row, column = row+1, 0
		}
	}
	s.Changed = true
}

func (s *Screen) newline() {
	if s.Row++; s.Row < s.Rows {
		return
	}
	s.Row--
	for i := 1; i < s.Rows; i++ {
		copy(s.Cells[i-1][:s.Columns], s.Cells[i][:s.Columns])
	}
	s.erase(s.Row, 0, s.Row, s.Columns-1)
}

// Put takes the next byte of the output.
func (s *Screen) Put(c byte) {
	if c == 0x1b {
		s.missing = 0
		if s.state == command || s.state == commandEscape {
			s.state = commandEscape
		} else {
			s.state = escape
		}
		return
	}
	if c == 0x18 || c == 0x1a { // CAN and SUB cancel a partial sequence.
		s.missing, s.state = 0, text
		return
	}
	switch s.state {
	case text:
		s.character(c)
	case escape:
		s.state = text
		switch c {
		case '[':
			s.state, s.private, s.count = control, false, 0
			clear(s.values[:])
		case ']', 'P', '^', '_':
			s.state = command
		case '(', ')', '#', '%':
			s.state = skip
		case '7':
			s.saved = s.cursor
		case '8':
			s.cursor, s.Changed = s.saved, true
		case 'c':
			s.Init(s.Columns, s.Rows)
		case 'D':
			s.newline()
		case 'E':
			s.Column = 0
			s.newline()
		}
	case control:
		s.parameter(c)
	case command, commandEscape:
		if c == 7 || s.state == commandEscape && c == '\\' {
			s.state = text
		} else {
			s.state = command
		}
	case skip:
		s.state = text
	}
}

func (s *Screen) character(c byte) {
	if c < ' ' || c == 127 {
		s.missing = 0
	}
	switch {
	case c == '\r':
		s.Column = 0
	case c == '\n':
		s.newline()
	case c == '\b':
		// At the end of a line the cursor stays on the last character.
		if s.continues {
			s.continues = false
		} else if s.Column > 0 {
			s.Column--
		}
		s.Changed = true
		return
	case c == '\t':
		s.Column = min(s.Column&^7+8, s.Columns-1)
	case c < ' ' || c == 127:
		return
	default:
		if r, ok := s.decode(c); ok {
			s.show(r)
		}
		return
	}
	s.continues, s.Changed = false, true
}

// decode collects the bytes of a character. A wrong one gives a question mark
// once, and the rest of its sequence nothing.
func (s *Screen) decode(c byte) (rune, bool) {
	if c&0xc0 == 0x80 {
		if s.missing == 0 {
			return 0, false
		}
		s.char = s.char<<6 | rune(c&0x3f)
		s.missing--
		if s.missing != 0 {
			return 0, false
		}
		if s.char < s.minimum || s.char > 0x10ffff || s.char >= 0xd800 && s.char <= 0xdfff {
			return unknown, true
		}
		return s.char, true
	}
	s.missing = 0
	switch {
	case c < 0x80:
		return rune(c), true
	case c >= 0xc2 && c < 0xe0:
		s.char, s.missing, s.minimum = rune(c&0x1f), 1, 0x80
	case c >= 0xe0 && c < 0xf0:
		s.char, s.missing, s.minimum = rune(c&0x0f), 2, 0x800
	case c >= 0xf0 && c < 0xf5:
		s.char, s.missing, s.minimum = rune(c&0x07), 3, 0x10000
	default:
		return unknown, true
	}
	return 0, false
}

func (s *Screen) show(r rune) {
	glyph, width := find(r)
	for ; width > 0; width-- {
		if s.continues {
			s.Column = 0
			s.newline()
		}
		s.Cells[s.Row][s.Column] = s.style | Cell(glyph)
		s.Changed = true
		if s.continues = s.Column == s.Columns-1; !s.continues {
			s.Column++
		}
		glyph = ' ' // the other half
	}
}

// mode follows the settings that change what is on the screen.
func (s *Screen) mode(n int, on bool) {
	switch n {
	case 25:
		s.Hidden, s.Changed = !on, true
	case 1004:
		s.Focus = on
	case 47, 1047, 1049:
		if on == s.second {
			return
		}
		s.second = on
		if on {
			s.first, s.firstCursor, s.firstSaved = s.Cells, s.cursor, s.saved
			s.cursor, s.saved = cursor{}, cursor{}
			s.erase(0, 0, s.Rows-1, s.Columns-1)
		} else {
			s.Cells, s.cursor, s.saved = s.first, s.firstCursor, s.firstSaved
			s.Changed = true
		}
	}
}

func (s *Screen) move(row, column int) {
	s.Row = min(max(row, 0), s.Rows-1)
	s.Column = min(max(column, 0), s.Columns-1)
	s.continues, s.Changed = false, true
}

func (s *Screen) parameter(c byte) {
	switch {
	case c >= '0' && c <= '9':
		if s.count < len(s.values) {
			s.values[s.count] = min(s.values[s.count]*10+int(c-'0'), 9999)
		}
		return
	case c == ';':
		s.count++
		return
	case c >= '<' && c <= '?':
		s.private = true
		return
	case c < '@':
		return
	}
	s.state = text
	if s.private {
		if c == 'h' || c == 'l' {
			for _, n := range s.values[:min(s.count+1, len(s.values))] {
				s.mode(n, c == 'h')
			}
		}
		return
	}
	n, m := s.values[0], s.values[1]
	step := max(n, 1)
	end := s.Columns - 1
	switch c {
	case 'm':
		if s.count < len(s.values) {
			s.colors(s.values[:s.count+1])
		}
	case 'A':
		s.move(s.Row-step, s.Column)
	case 'B':
		s.move(s.Row+step, s.Column)
	case 'C':
		s.move(s.Row, s.Column+step)
	case 'D':
		s.move(s.Row, s.Column-step)
	case 'G':
		s.move(s.Row, step-1)
	case 'd':
		s.move(step-1, s.Column)
	case 'H', 'f':
		s.move(step-1, max(m, 1)-1)
	case 'J':
		switch n {
		case 0:
			s.erase(s.Row, s.Column, s.Rows-1, end)
		case 1:
			s.erase(0, 0, s.Row, s.Column)
		default:
			s.erase(0, 0, s.Rows-1, end)
		}
	case 'K':
		switch n {
		case 0:
			s.erase(s.Row, s.Column, s.Row, end)
		case 1:
			s.erase(s.Row, 0, s.Row, s.Column)
		default:
			s.erase(s.Row, 0, s.Row, end)
		}
	case 'P', 'X', '@': // delete, erase or insert characters
		line := s.Cells[s.Row][s.Column:s.Columns]
		step = min(step, len(line))
		if c == 'P' {
			copy(line, line[step:])
			line = line[len(line)-step:]
		} else if c == '@' {
			for i := len(line) - 1; i >= step; i-- {
				line[i] = line[i-step]
			}
		}
		for i := range line[:step] {
			line[i] = s.blank()
		}
		s.Changed = true
	case 's':
		s.saved = s.cursor
	case 'u':
		s.cursor, s.Changed = s.saved, true
	}
}

func (s *Screen) blank() Cell { return s.style&paperMask | ' ' }

func (s *Screen) colors(values []int) {
	for i := 0; i < len(values); i++ {
		n := values[i]
		switch {
		case n == 0:
			s.style = 0
		case n == 7:
			s.style |= reverse
		case n == 27:
			s.style &^= reverse
		case n >= 30 && n <= 37:
			s.ink(n - 30)
		case n >= 90 && n <= 97:
			s.ink(n - 90 + 8)
		case n >= 40 && n <= 47:
			s.paper(n - 40)
		case n >= 100 && n <= 107:
			s.paper(n - 100 + 8)
		case n == 39:
			s.style &^= inkMask
		case n == 49:
			s.style &^= paperMask
		case n == 38 || n == 48:
			// An indexed or RGB value can contain what looks like a reset.
			if i+1 >= len(values) {
				return
			}
			color := 0
			switch {
			case values[i+1] == 5 && i+2 < len(values):
				color = min(values[i+2], 255)
				i += 2
			case values[i+1] == 2 && i+4 < len(values):
				color = nearest(values[i+2], values[i+3], values[i+4])
				i += 4
			default:
				return
			}
			if n == 38 {
				s.ink(color)
			} else {
				s.paper(color)
			}
		}
	}
}

func (s *Screen) ink(n int)   { s.style = s.style&^inkMask | Cell(n+1)<<inkShift }
func (s *Screen) paper(n int) { s.style = s.style&^paperMask | Cell(n+1)<<paperShift }
