// Package firmware is a model of how a Raspberry Pi finds what it starts from
// a card. It is written from the official documentation of autoboot.txt,
// config.txt and tryboot, and shares no code with the tools that make cards.
package firmware

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"
)

// A Start is what the firmware has chosen.
type Start struct {
	Partition int
	Config    map[string]string // for the given board
	Kernel    []byte
}

// Choose reads a card like the firmware of a board, "pi4" or "pi5". The flag
// tryboot is for one start only, so the caller forgets it afterwards.
func Choose(card io.ReaderAt, board string, tryboot bool) (*Start, error) {
	parts, err := partitions(card)
	if err != nil {
		return nil, err
	}
	first := 0 // the first bootable partition is the default
	var auto map[string]string
	for i := range parts {
		if parts[i] == nil {
			continue
		}
		// autoboot.txt is looked up in the first FAT partition.
		if text, err := parts[i].file("AUTOBOOT.TXT"); err == nil {
			if len(text) > 512 {
				return nil, fmt.Errorf("autoboot.txt has more than 512 bytes")
			}
			auto = settings(text, map[string]bool{"all": true, "tryboot": tryboot})
		}
		break
	}
	if n, ok := auto["boot_partition"]; ok {
		if _, err := fmt.Sscan(n, &first); err != nil || first < 1 || first > 4 {
			return nil, fmt.Errorf("boot_partition=%s", n)
		}
		first--
	}
	name := "CONFIG.TXT"
	if tryboot && auto["tryboot_a_b"] != "1" {
		name = "TRYBOOT.TXT"
	}
	// PARTITION_WALK goes on with the next ones if that is not bootable.
	for i := range parts {
		n := (first + i) % len(parts)
		p := parts[n]
		if p == nil || !p.bootable(board) {
			continue
		}
		text, err := p.file(name)
		if err != nil {
			return nil, err
		}
		config := settings(text, map[string]bool{"all": true, board: true, "tryboot": tryboot})
		kernel, err := p.file(strings.ToUpper(config["kernel"]))
		if err != nil {
			return nil, err
		}
		return &Start{n + 1, config, kernel}, nil
	}
	return nil, fmt.Errorf("no bootable partition")
}

// settings reads a file with filters. One that the caller does not name leaves
// out what follows.
func settings(text []byte, filters map[string]bool) map[string]string {
	values, use := map[string]string{}, true
	for line := range strings.Lines(string(text)) {
		line = strings.TrimSpace(line)
		if len(line) > 98 {
			line = line[:98]
		}
		if strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			use = filters[strings.Trim(line, "[]")]
		} else if key, value, ok := strings.Cut(line, "="); ok && use {
			values[key] = value
		}
	}
	return values
}

type fat struct {
	r                  io.ReaderAt
	at                 int64
	perCluster, sector int
	table              []byte
	data               int64
	root               uint32
}

func partitions(card io.ReaderAt) (parts [4]*fat, err error) {
	mbr := make([]byte, 512)
	if _, err := card.ReadAt(mbr, 0); err != nil {
		return parts, err
	}
	if mbr[510] != 0x55 || mbr[511] != 0xaa {
		return parts, fmt.Errorf("no partition table")
	}
	last := uint32(0)
	for i := range parts {
		entry := mbr[446+16*i:]
		start, size := binary.LittleEndian.Uint32(entry[8:]), binary.LittleEndian.Uint32(entry[12:])
		if entry[4] == 0 {
			continue
		}
		if start < last {
			return parts, fmt.Errorf("partition %d is not in the order of the disk", i+1)
		}
		last = start + size
		if entry[4] != 0x0b && entry[4] != 0x0c && entry[4] != 0xef {
			continue
		}
		if parts[i], err = open(card, int64(start)*512, size); err != nil {
			parts[i], err = nil, nil // the slot is empty, or an update is on its way
		}
	}
	return parts, nil
}

func open(r io.ReaderAt, at int64, sectors uint32) (*fat, error) {
	b := make([]byte, 512)
	if _, err := r.ReadAt(b, at); err != nil {
		return nil, err
	}
	u16, u32 := binary.LittleEndian.Uint16, binary.LittleEndian.Uint32
	if b[510] != 0x55 || b[511] != 0xaa || string(b[82:90]) != "FAT32   " || u16(b[11:]) != 512 || b[13] == 0 || b[16] == 0 || u32(b[32:]) > sectors {
		return nil, fmt.Errorf("no FAT32")
	}
	f := &fat{r: r, at: at, perCluster: int(b[13]), root: u32(b[44:])}
	reserved, length := int64(u16(b[14:])), int64(u32(b[36:]))
	f.data = at + (reserved+int64(b[16])*length)*512
	f.table = make([]byte, length*512)
	if _, err := r.ReadAt(f.table, at+reserved*512); err != nil {
		return nil, err
	}
	if clusters := (int64(u32(b[32:])) - (f.data-at)/512) / int64(f.perCluster); clusters < 65525 {
		return nil, fmt.Errorf("%d clusters are too few for FAT32", clusters)
	}
	return f, nil
}

func (f *fat) chain(cluster uint32, size int64) ([]byte, error) {
	var out []byte
	part := make([]byte, f.perCluster*512)
	for cluster&0x0fffffff < 0x0ffffff8 {
		cluster &= 0x0fffffff
		if cluster < 2 || int(cluster)*4+4 > len(f.table) || size >= 0 && int64(len(out)) > size {
			return nil, fmt.Errorf("bad cluster chain")
		}
		if _, err := f.r.ReadAt(part, f.data+int64(cluster-2)*int64(len(part))); err != nil {
			return nil, err
		}
		out = append(out, part...)
		cluster = binary.LittleEndian.Uint32(f.table[cluster*4:])
	}
	if size >= 0 {
		if int64(len(out)) < size {
			return nil, fmt.Errorf("short cluster chain")
		}
		out = out[:size]
	}
	return out, nil
}

// file reads one in the root directory, whose name is in capitals.
func (f *fat) file(name string) ([]byte, error) {
	dir, err := f.chain(f.root, -1)
	if err != nil {
		return nil, err
	}
	for ; len(dir) >= 32 && dir[0] != 0; dir = dir[32:] {
		stem, ext := strings.TrimRight(string(dir[:8]), " "), strings.TrimRight(string(dir[8:11]), " ")
		if dir[11]&0x18 == 0 && dir[0] != 0xe5 && stem+"."+ext == name {
			first := uint32(binary.LittleEndian.Uint16(dir[20:]))<<16 | uint32(binary.LittleEndian.Uint16(dir[26:]))
			return f.chain(first, int64(binary.LittleEndian.Uint32(dir[28:])))
		}
	}
	return nil, fmt.Errorf("no %s", name)
}

func (f *fat) bootable(board string) bool {
	name := "CONFIG.TXT"
	if board == "pi4" {
		name = "START4.ELF"
	}
	_, err := f.file(name)
	return err == nil
}
