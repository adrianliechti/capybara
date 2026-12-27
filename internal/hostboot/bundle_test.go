package hostboot

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"
)

func TestUnpack(t *testing.T) {
	// Nine single-byte payloads, encoded as a literal-only LZ4 block.
	b := make([]byte, Header)
	copy(b, Magic)
	for i := range (Images{}) {
		b[len(Magic)+4*i] = 1
	}
	files := []byte("abcdefghi")
	crc := crc32.Update(crc32.ChecksumIEEE(b[:Header-4]), crc32.IEEETable, files)
	binary.LittleEndian.PutUint32(b[Header-4:], crc)
	b = append(b, 2, 33, 76, 24, 10, 0, 0, 0, 0x90)
	b = append(b, files...)
	unpack := func(src []byte, room int) (Images, int) {
		arena := make([]byte, len(src)+room)
		return Unpack(arena, copy(arena, src))
	}
	images, n := unpack(b, len(files))
	if n != len(files) {
		t.Fatal(n)
	}
	for i, image := range images {
		if len(image) != 1 || cap(image) != 1 || image[0] != files[i] {
			t.Fatalf("image %d: %x", i, image)
		}
	}
	if _, n := unpack(b, len(files)-1); n != 0 {
		t.Fatal("accepted overlapping buffers")
	}
	for i := range b {
		if _, n := unpack(b[:i], 64); n != 0 {
			t.Errorf("accepted truncated package of %d bytes", i)
		}
		b[i] ^= 0x80
		if _, n := unpack(b, 64); n != 0 {
			t.Errorf("accepted changed byte %d", i)
		}
		b[i] ^= 0x80
	}
}

func TestMatches(t *testing.T) {
	b := make([]byte, 27)
	compressed := []byte{0x2f, 'a', 'b', 2, 0, 1, 0x50, 'c', 'd', 'e', 'f', 'g'}
	if !decode(b, compressed) || !bytes.Equal(b, []byte("abababababababababababcdefg")) {
		t.Fatalf("%q", b)
	}
	for _, bad := range [][]byte{{0, 0, 0}, {0, 1, 0}, {0xf0, 255}, {0x1f, 'x', 1, 0}, {0x1f, 'x', 1, 0, 255, 0}, {0x10}} {
		if decode(b, bad) {
			t.Errorf("accepted %x", bad)
		}
	}
}

func TestUnpackAcrossBlocks(t *testing.T) {
	// One image straddles the legacy LZ4 block boundary. Start the second
	// block with literals, since it cannot refer back to the first one.
	files := make([]byte, blockSize+len(Images{}))
	copy(files[blockSize:], "abcdefghi")
	header := make([]byte, Header)
	copy(header, Magic)
	for i := range (Images{}) {
		header[len(Magic)+4*i] = 1
	}
	binary.LittleEndian.PutUint32(header[len(Magic):], blockSize+1)
	crc := crc32.Update(crc32.ChecksumIEEE(header[:Header-4]), crc32.IEEETable, files)
	binary.LittleEndian.PutUint32(header[Header-4:], crc)
	data := binary.LittleEndian.AppendUint32(header, 0x184c2102)
	// One zero byte, a long offset-one match and five trailing zeros.
	block := []byte{0x1f, 0, 1, 0}
	left := blockSize - 1 - 4 - 15 - 5
	for left >= 255 {
		block = append(block, 255)
		left -= 255
	}
	block = append(block, byte(left), 0x50, 0, 0, 0, 0, 0)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(block)))
	data = append(data, block...)
	data = binary.LittleEndian.AppendUint32(data, uint32(1+len(Images{})))
	data = append(data, byte(len(Images{})<<4))
	data = append(data, files[blockSize:]...)
	arena := make([]byte, len(data)+len(files))
	images, n := Unpack(arena, copy(arena, data))
	if n != len(files) || !bytes.Equal(arena[:n], files) || images[0][blockSize] != 'a' || images[1][0] != 'b' {
		t.Fatal("lost the image boundary")
	}
}
