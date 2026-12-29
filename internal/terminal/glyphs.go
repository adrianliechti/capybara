package terminal

// A glyph is a number below 1024 for what a cell shows. ASCII has its own
// codes. The others are drawn from a description, not from a font.
const (
	accents = 0xc0  // Latin-1 letters, up to 0xff
	braille = 0x100 // U+2800 to U+28FF
	boxes   = 0x200 // U+2500 to U+259F, lines and blocks
	symbols = 0x2a0 // see symbolRunes

	unknown = '?'
)

// Letters below the accents, from U+00C0 and again from U+00E0 in lower case.
// The marks are grave, acute, circumflex, tilde, diaeresis, ring and cedilla.
const (
	accentLetters = "AAAAAAACEEEEIIIIDNOOOOOxOUUUUYPs"
	accentMarks   = "\x01\x02\x03\x04\x05\x06\x00\x07\x01\x02\x03\x05\x01\x02\x03\x05" +
		"\x00\x04\x01\x02\x03\x04\x05\x00\x00\x01\x02\x03\x05\x02\x00\x00"
)

// Two rows for each mark, with the left column at bit 0.
const markRows = "\x02\x04\x08\x04\x04\x0a\x0a\x05\x0a\x00\x0e\x0a"

var symbolRunes = [...]uint16{
	0x00ab, 0x00b0, 0x00b7, 0x00bb, 0x00df, 0x2013, 0x2014, 0x2022, 0x2026, 0x2039, 0x203a, 0x20ac,
	0x2190, 0x2191, 0x2192, 0x2193, 0x2194, 0x21b3, 0x21b5, 0x2248, 0x2260, 0x2264, 0x2265, 0x2387,
	0x23ce, 0x25a0, 0x25a1, 0x25aa, 0x25b2, 0x25b4, 0x25b6, 0x25b8, 0x25bc, 0x25be, 0x25c0, 0x25c2,
	0x25c6, 0x25c7, 0x25c9, 0x25cb, 0x25cc, 0x25cf, 0x2605, 0x2610, 0x2611, 0x26a0, 0x2713, 0x2714,
	0x2715, 0x2717, 0x2718, 0x2731, 0x2736, 0x273b, 0x276e, 0x276f,
}

// Five columns for each, with the upper row at bit 0, as in the ASCII font.
const symbolColumns = "\x08\x14\x2a\x14\x22\x00\x06\x09\x06\x00\x00\x00\x08\x00\x00\x22\x14\x2a\x14\x08" +
	"\x7c\x02\x4a\x4c\x30\x00\x08\x08\x08\x00\x08\x08\x08\x08\x08\x00\x1c\x1c\x1c\x00" +
	"\x40\x00\x40\x00\x40\x08\x14\x22\x00\x00\x00\x00\x22\x14\x08\x14\x3e\x55\x41\x22" +
	"\x08\x1c\x2a\x08\x08\x04\x02\x7f\x02\x04\x08\x08\x2a\x1c\x08\x10\x20\x7f\x20\x10" +
	"\x08\x1c\x08\x1c\x08\x1e\x10\x54\x38\x10\x10\x38\x54\x10\x1e\x28\x14\x28\x14\x00" +
	"\x14\x34\x1c\x16\x14\x48\x54\x54\x62\x62\x62\x62\x54\x54\x48\x02\x02\x1c\x20\x22" +
	"\x10\x38\x54\x10\x1e\x3e\x3e\x3e\x3e\x3e\x3e\x22\x22\x22\x3e\x00\x1c\x1c\x1c\x00" +
	"\x20\x38\x3e\x38\x20\x10\x18\x1c\x18\x10\x3e\x3e\x1c\x1c\x08\x00\x3e\x1c\x08\x00" +
	"\x02\x0e\x3e\x0e\x02\x04\x0c\x1c\x0c\x04\x08\x1c\x1c\x3e\x3e\x00\x08\x1c\x3e\x00" +
	"\x08\x1c\x3e\x1c\x08\x08\x14\x22\x14\x08\x1c\x22\x2a\x22\x1c\x1c\x22\x22\x22\x1c" +
	"\x14\x00\x22\x00\x14\x1c\x3e\x3e\x3e\x1c\x24\x1c\x0f\x1c\x24\x3e\x22\x22\x22\x3e" +
	"\x3e\x2a\x32\x2a\x3e\x60\x5c\x57\x5c\x60\x10\x20\x10\x08\x04\x30\x60\x30\x18\x0c" +
	"\x22\x14\x08\x14\x22\x22\x14\x08\x14\x22\x36\x1c\x08\x1c\x36\x2a\x1c\x3e\x1c\x2a" +
	"\x2a\x1c\x3e\x1c\x2a\x2a\x1c\x3e\x1c\x2a\x08\x1c\x36\x63\x41\x41\x63\x36\x1c\x08"

// find returns the glyph of a character, and how many columns it takes.
func find(r rune) (glyph, width int) {
	switch {
	case r < 0x7f:
		return int(r), 1
	case r >= 0x300 && r < 0x370, r >= 0x200b && r <= 0x200f, r >= 0xfe00 && r <= 0xfe0f, r == 0xfeff:
		return 0, 0 // changes the one before it
	case r >= 0x2800 && r <= 0x28ff:
		return braille + int(r-0x2800), 1
	case r >= 0x2500 && r < 0x25a0:
		return boxes + int(r-0x2500), 1
	}
	for i, s := range symbolRunes {
		if rune(s) == r {
			return symbols + i, 1
		}
	}
	switch {
	case r >= 0xc0 && r <= 0xff:
		return int(r), 1
	case r == 0xa0 || r == 0x202f:
		return ' ', 1
	case r >= 0x2010 && r <= 0x2015:
		return '-', 1
	case r == 0x2018 || r == 0x2019:
		return '\'', 1
	case r >= 0x201c && r <= 0x201e:
		return '"', 1
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe6f, r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1f64f, r >= 0x1f680 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x3fffd:
		return unknown, 2 // Asian characters and emoji
	}
	return unknown, 1
}

const (
	letters = 0x7f - ' '
	latin   = braille - accents
	// AtlasSize is the number of glyphs in the generated font.
	AtlasSize = letters + latin + symbols - boxes + len(symbolRunes)
)

// AtlasCharacters lists the characters in the order used by the font builder.
func AtlasCharacters() string {
	var s [AtlasSize]rune
	for g := range symbols + len(symbolRunes) {
		if n, ok := Atlas(g); ok {
			switch {
			case g >= symbols:
				s[n] = rune(symbolRunes[g-symbols])
			case g >= boxes:
				s[n] = rune(0x2500 + g - boxes)
			default:
				s[n] = rune(g)
			}
		}
	}
	return string(s[:])
}

// Atlas returns the place of a glyph in a font that has ASCII, the accented
// letters, the lines and blocks, and the symbols. Braille is not in it.
func Atlas(glyph int) (int, bool) {
	switch {
	case glyph >= ' ' && glyph < 0x7f:
		return glyph - ' ', true
	case glyph >= accents && glyph <= 0xff:
		return letters + glyph - accents, true
	case glyph >= boxes && glyph < symbols+len(symbolRunes):
		return letters + latin + glyph - boxes, true
	}
	return 0, false
}

// Bitmap describes the cell of a glyph beyond ASCII: rows with the left column
// at bit 0, over an ASCII character.
type Bitmap [CellHeight]byte

func Draw(glyph int) (base byte, b Bitmap) {
	base = ' '
	switch {
	case glyph < 0x7f:
		return byte(glyph), b
	case glyph >= symbols && glyph < symbols+len(symbolRunes):
		columns := symbolColumns[5*(glyph-symbols):][:5]
		for x := range 5 {
			for y := range 8 {
				b[y+1] |= columns[x] >> y & 1 << x
			}
		}
	case glyph >= boxes && glyph < boxes+0x80:
		b.lines(glyph - boxes)
	case glyph >= boxes+0x80 && glyph < symbols:
		b.block(glyph - boxes - 0x80)
	case glyph >= braille && glyph < braille+0x100:
		// The dots 1 to 3 and 7 are on the left, 4 to 6 and 8 on the right.
		const at = "\x00\x02\x04\x01\x03\x05\x06\x07"
		for i := range 8 {
			if glyph>>i&1 != 0 {
				b[1+int(at[i]>>1)*2] |= 1 << (1 + at[i]&1*3)
			}
		}
	case glyph >= accents && glyph <= 0xff:
		n := glyph & 0x1f
		base = accentLetters[n]
		mark := int(accentMarks[n])
		top := 0
		if glyph >= 0xe0 {
			top = 1
			base |= 0x20
			if n == 0x1f { // the letter y with a diaeresis
				base, mark = 'y', 5
			}
		}
		if mark == 7 {
			b[8], b[9] = 4, 2
		} else if mark != 0 {
			b[top] |= markRows[2*mark-2]
			if top != 0 { // capitals have one free row
				b[top-1] |= markRows[2*mark-2]
				b[top] = markRows[2*mark-1]
			} else if mark == 5 {
				b[top] = 0x0a
			}
		}
	default:
		base = unknown
	}
	return base, b
}

const (
	up = 1 << iota
	right
	down
	left
)

// lines draws U+2500 to U+257F. In each group of variants the last one is
// heavy or double. Those that mix two weights look like the first.
func (b *Bitmap) lines(n int) {
	arms, weight := 0, 1
	group := func(first, size, shape int) {
		if n >= first && n < first+size {
			arms = shape
			if n == first+size-1 {
				weight = 2
			}
		}
	}
	switch {
	case n < 0x0c: // straight, whole or dashed
		arms, weight = left|right, 1+n&1
		if n < 4 && n >= 2 || n >= 4 && n&2 != 0 {
			arms = up | down
		}
	case n < 0x4c:
		group(0x0c, 4, right|down)
		group(0x10, 4, left|down)
		group(0x14, 4, up|right)
		group(0x18, 4, up|left)
		group(0x1c, 8, up|right|down)
		group(0x24, 8, up|left|down)
		group(0x2c, 8, left|right|down)
		group(0x34, 8, left|right|up)
		group(0x3c, 16, up|right|down|left)
	case n < 0x50:
		arms, weight = left|right, 1+n&1
		if n >= 0x4e {
			arms = up | down
		}
	case n < 0x6d:
		group(0x52, 3, right|down)
		group(0x55, 3, left|down)
		group(0x58, 3, up|right)
		group(0x5b, 3, up|left)
		group(0x5e, 3, up|right|down)
		group(0x61, 3, up|left|down)
		group(0x64, 3, left|right|down)
		group(0x67, 3, left|right|up)
		group(0x6a, 3, up|right|down|left)
		if n == 0x50 {
			arms, weight = left|right, 2
		} else if n == 0x51 {
			arms, weight = up|down, 2
		}
		if weight == 2 {
			weight = 3
		}
	case n < 0x71: // round corners
		arms = int("\x06\x0c\x09\x03"[n-0x6d])
	case n < 0x74: // diagonals
		for y := range CellHeight {
			x := y * CellWidth / CellHeight
			if n != 0x71 {
				b[y] |= 1 << x
			}
			if n != 0x72 {
				b[y] |= 1 << (CellWidth - 1 - x)
			}
		}
		return
	default: // half lines
		arms = int("\x08\x01\x02\x04"[n&3])
		if n >= 0x78 {
			weight = 2
		}
	}
	const x, y = 2, 4
	set := func(px, py int) { b[py] |= 1 << px }
	for i := range CellHeight {
		if i <= y && arms&up != 0 || i >= y && arms&down != 0 {
			if n >= 4 && n < 0x0c && i%3 == 2 {
				continue
			}
			if weight != 3 {
				set(x, i)
			}
			if weight == 2 {
				set(x+1, i)
			} else if weight == 3 {
				set(x-1, i)
				set(x+1, i)
			}
		}
	}
	for i := range CellWidth {
		if i <= x && arms&left != 0 || i >= x && arms&right != 0 {
			if n >= 4 && n < 0x0c && i%3 == 2 {
				continue
			}
			if weight != 3 {
				set(i, y)
			}
			if weight == 2 {
				set(i, y+1)
			} else if weight == 3 {
				set(i, y-1)
				set(i, y+1)
			}
		}
	}
}

// block draws U+2580 to U+259F.
func (b *Bitmap) block(n int) {
	const full = 1<<CellWidth - 1
	area := func(top, bottom int, row byte) {
		for y := top; y < bottom; y++ {
			b[y] |= row
		}
	}
	const half = CellHeight / 2
	const leftHalf, rightHalf = byte(7), byte(0x38)
	switch {
	case n == 0:
		area(0, half, full)
	case n <= 8:
		area(CellHeight-(n*CellHeight+4)/8, CellHeight, full)
	case n < 0x10:
		area(0, CellHeight, 1<<max(1, ((0x10-n)*CellWidth+4)/8)-1)
	case n == 0x10:
		area(0, CellHeight, rightHalf)
	case n < 0x14:
		for y := range CellHeight {
			b[y] = "\x09\x24\x15\x2a\x36\x1b"[2*(n-0x11)+y&1]
		}
	case n == 0x14:
		area(0, 1, full)
	case n == 0x15:
		area(0, CellHeight, 1<<(CellWidth-1))
	default: // quadrants: upper left, upper right, lower left, lower right
		q := "\x04\x08\x01\x0d\x09\x07\x0b\x02\x06\x0e"[n-0x16]
		if q&1 != 0 {
			area(0, half, leftHalf)
		}
		if q&2 != 0 {
			area(0, half, rightHalf)
		}
		if q&4 != 0 {
			area(half, CellHeight, leftHalf)
		}
		if q&8 != 0 {
			area(half, CellHeight, rightHalf)
		}
	}
}

// RGB returns a color of the usual palette of 256, from 16 on. The kernel has
// the first 16.
func RGB(n int) uint32 {
	if n >= 232 {
		return uint32(8+10*(n-232)) * 0x010101
	}
	n -= 16
	level := func(v int) uint32 {
		if v == 0 {
			return 0
		}
		return uint32(55 + 40*v)
	}
	return level(n/36)<<16 | level(n/6%6)<<8 | level(n%6)
}

// nearest finds the color of the palette that is closest to an RGB value.
func nearest(r, g, b int) int {
	r, g, b = min(r, 255), min(g, 255), min(b, 255)
	step := func(v int) int {
		if v < 48 {
			return 0
		}
		return min(5, max(1, (v-35)/40))
	}
	cube := 16 + 36*step(r) + 6*step(g) + step(b)
	gray := 232 + min(23, max(0, ((r+g+b)/3-3)/10))
	distance := func(n int) int {
		c := RGB(n)
		dr, dg, db := r-int(c>>16), g-int(c>>8&255), b-int(c&255)
		return dr*dr + dg*dg + db*db
	}
	if distance(gray) < distance(cube) {
		return gray
	}
	return cube
}
