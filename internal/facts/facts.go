// Package facts writes JSON for a kernel without a heap. A name is empty for
// what is in a list, and nobody checks that names and brackets are right.
package facts

type Writer struct {
	Put  func(byte)
	more bool // the next value needs a comma before it
}

func (w *Writer) name(name string) {
	if w.more {
		w.Put(',')
	}
	w.more = true
	if name != "" {
		w.quote(name)
		w.Put(':')
	}
}

func (w *Writer) quote(text string) {
	w.Put('"')
	for i := range len(text) {
		w.escape(text[i])
	}
	w.Put('"')
}

// escape turns what is not printable ASCII into question marks.
func (w *Writer) escape(ch byte) {
	switch {
	case ch < ' ' || ch >= 127:
		ch = '?'
	case ch == '"' || ch == '\\':
		w.Put('\\')
	}
	w.Put(ch)
}

// Open starts an object, a list or, with a quotation mark, a text that the
// caller writes. Close ends it.
func (w *Writer) Open(name string, bracket byte) {
	w.name(name)
	w.Put(bracket)
	w.more = false
}

func (w *Writer) Close(bracket byte) {
	w.Put(bracket)
	w.more = true
}

func (w *Writer) Number(name string, n uint64) {
	w.name(name)
	unit := uint64(1)
	for n/unit >= 10 {
		unit *= 10
	}
	for ; unit != 0; unit /= 10 {
		w.Put('0' + byte(n/unit%10))
	}
}

func (w *Writer) Flag(name string, on bool) {
	w.name(name)
	word := "false"
	if on {
		word = "true"
	}
	for i := range len(word) {
		w.Put(word[i])
	}
}

func (w *Writer) Text(name, text string) {
	w.name(name)
	w.quote(text)
}

func (w *Writer) Bytes(name string, text []byte) {
	w.name(name)
	w.Put('"')
	for _, ch := range text {
		w.escape(ch)
	}
	w.Put('"')
}
