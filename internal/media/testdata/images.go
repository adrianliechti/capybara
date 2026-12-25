// Package mediaimage supplies small, self-contained formatter images to
// the driver and QEMU integration tests. It is never linked into the kernel.
package mediaimage

import (
	"compress/gzip"
	"embed"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

//go:embed *.gz
var images embed.FS

// Real formatter output. A fixture contains the original size and a list
// of nonzero pages. Reverse testdata/pack.go's word deltas to recover it.
func Read(t testing.TB, kind string) []byte {
	t.Helper()
	var data []byte
	Pages(t, kind, func(size uint64) {
		if size > 128<<20 {
			t.Fatal("use Pages for a large image")
		}
		data = make([]byte, size)
	}, func(off uint64, page []byte) { copy(data[off:], page) })
	return data
}

// Pages streams a sparse image without allocating its nominal capacity.
func Pages(t testing.TB, kind string, begin func(uint64), add func(uint64, []byte)) {
	t.Helper()
	file, err := images.Open(strings.ToLower(kind) + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var size, off uint64
	if err := binary.Read(gz, binary.LittleEndian, &size); err != nil || size == 0 || size%4096 != 0 || size > 2<<40 {
		t.Fatal("invalid fixture header", err)
	}
	begin(size)
	var page [4096]byte
	var next uint64
	for {
		if err := binary.Read(gz, binary.LittleEndian, &off); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if off < next || off%4096 != 0 || off > size-4096 {
			t.Fatal("invalid page offset", off)
		}
		next = off + 4096
		b := page[:]
		if _, err := io.ReadFull(gz, b); err != nil {
			t.Fatal(err)
		}
		for i := 2; i < len(b); i++ {
			b[i] ^= b[i-2]
		}
		add(off, b)
	}
}
