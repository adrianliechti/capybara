//go:build ignore

// Pack an empty mkfs image or an APFS image with a small seed directory
// for the in-memory tests. See README.md in this directory.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	in, err := os.Open(os.Args[1])
	check(err)
	defer in.Close()
	info, err := in.Stat()
	check(err)
	out, err := os.Create(os.Args[2])
	check(err)
	gz := gzip.NewWriter(out)
	check(binary.Write(gz, binary.LittleEndian, uint64(info.Size())))
	var page, zeros [4096]byte
	for off := 0; int64(off) < info.Size(); off += len(page) {
		_, err = io.ReadFull(in, page[:])
		check(err)
		if page == zeros {
			continue
		}
		check(binary.Write(gz, binary.LittleEndian, uint64(off)))
		// Delta-code 16-bit values, especially the NTFS uppercase table.
		for i := len(page) - 1; i >= 2; i-- {
			page[i] ^= page[i-2]
		}
		_, err = io.Copy(gz, bytes.NewReader(page[:]))
		check(err)
	}
	check(gz.Close())
	check(out.Close())
}
