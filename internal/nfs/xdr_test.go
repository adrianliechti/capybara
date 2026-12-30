package nfs

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func words(nums ...uint32) []byte {
	var b []byte
	for _, n := range nums {
		b = binary.BigEndian.AppendUint32(b, n)
	}
	return b
}

func TestRecordFragments(t *testing.T) {
	var stream bytes.Buffer
	stream.Write(words(3))
	stream.WriteString("abc")
	stream.Write(words(0, 0x80000001))
	stream.WriteByte('d')
	stream.Write(words(0x80000002))
	stream.WriteString("ef")
	for _, want := range []string{"abcd", "ef"} {
		b, err := readRecord(&stream, make([]byte, 4))
		if err != nil || string(b) != want {
			t.Fatalf("read %q, %v, want %q", b, err, want)
		}
	}
	for _, bad := range [][]byte{nil, words(0x80000005), words(0xffffffff), words(0x80000004), words(2, 0x41428000, 0x00040000), make([]byte, 4*(maxFragments+1))} {
		if _, err := readRecord(bytes.NewReader(bad), make([]byte, 4)); err == nil {
			t.Fatalf("accepted incomplete or oversized record %x", bad)
		}
	}
}

func TestXDRBounds(t *testing.T) {
	var data encoder
	data.opaque([]byte("abc"))
	data.hyper(1<<63 | 7)
	data.bitmap(bits(0, 31, 32, 63, 75))
	for n := range len(data) + 1 {
		d := decoder{b: data[:n]}
		b, v := d.opaque(3), d.hyper()
		mask, extra := d.bitmap()
		if n < len(data) && !d.bad {
			t.Fatalf("accepted prefix of %d bytes", n)
		}
		if n == len(data) && (!d.done() || string(b) != "abc" || v != 1<<63|7 || extra || mask != bits(0, 31, 32, 63, 75)) {
			t.Fatal("XDR round trip")
		}
	}
	for _, bad := range [][]byte{words(0xffffffff), words(1, 0x41000001), words(5, 1)} {
		d := decoder{b: bad}
		d.opaque(maxRecord)
		if !d.bad {
			t.Fatalf("accepted invalid opaque %x", bad)
		}
	}
	for _, bad := range []string{".", "..", "", "a/b", "/x", "a\x00b", "\xff", strings.Repeat("x", 256)} {
		var name encoder
		name.opaque([]byte(bad))
		d := decoder{b: name}
		if _, st := d.component(); st == ok {
			t.Fatalf("accepted %q", bad)
		}
	}
}
