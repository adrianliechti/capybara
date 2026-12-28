// Package terminal is the text of a display: a grid of characters that
// follows what a VT100 would do with the output of a shell. It understands
// the eight ANSI colors and scrolls as a whole. The kernel draws it.
package terminal

const (
	MaxColumns = 128
	MaxRows    = 64

	// Of a character, in dots of the font with the space around it.
	CellWidth  = 6
	CellHeight = 10
)

// A Cell keeps a printable ASCII character and its colors together when
// lines scroll or the editor shifts text. Color zero is the default.
type Cell uint16

func (c Cell) Glyph() byte     { return byte(c) & 0x7f }
func (c Cell) Foreground() int { return int(c >> 8 & 15) }
func (c Cell) Background() int { return int(c >> 12) }

type Screen struct {
	Columns, Rows int
	Row, Column   int  // of the cursor
	Changed       bool // since the caller last cleared it

	Cells [MaxRows][MaxColumns]Cell
	style Cell

	state     byte
	private   bool
	values    [8]int
	count     int
	savedRow  int
	savedCol  int
	continues bool // the next character starts a new line
}

const (
	text = iota
	escape
	control // after ESC [
	command // a string for the terminal's owner, up to BEL or ESC \
	skip    // one byte, e.g. of a character set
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
			s.savedRow, s.savedCol = s.Row, s.Column
		case '8':
			s.move(s.savedRow, s.savedCol)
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
	case command:
		if c == 7 || c == '\\' {
			s.state = text
		}
	case skip:
		s.state = text
	}
}

func (s *Screen) character(c byte) {
	switch {
	case c == 0x1b:
		s.state = escape
		return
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
	case c < ' ' || c == 127 || c&0xc0 == 0x80: // also the rest of UTF-8
		return
	default:
		if c > 127 {
			c = '?'
		}
		if s.continues {
			s.Column = 0
			s.newline()
		}
		s.Cells[s.Row][s.Column] = s.style | Cell(c)
		s.Changed = true
		if s.continues = s.Column == s.Columns-1; !s.continues {
			s.Column++
		}
		return
	}
	s.continues, s.Changed = false, true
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
	case c == 0x1b:
		s.state = escape
		return
	}
	s.state = text
	if s.private {
		return // modes of a real terminal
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
		s.savedRow, s.savedCol = s.Row, s.Column
	case 'u':
		s.move(s.savedRow, s.savedCol)
	}
}

func (s *Screen) blank() Cell { return s.style&0xf000 | ' ' }

func (s *Screen) colors(values []int) {
	for i := 0; i < len(values); i++ {
		n := values[i]
		switch {
		case n == 0:
			s.style = 0
		case n >= 30 && n <= 37:
			s.style = s.style&0xf000 | Cell(n-29)<<8
		case n >= 40 && n <= 47:
			s.style = s.style&0x0f00 | Cell(n-39)<<12
		case n == 39:
			s.style &= 0xf000
		case n == 49:
			s.style &= 0x0f00
		case n == 38 || n == 48:
			// An indexed or RGB value can contain what looks like a reset.
			if i+1 >= len(values) {
				return
			}
			switch values[i+1] {
			case 5:
				i += 2
			case 2:
				i += 4
			default:
				return
			}
		}
	}
}
