package bootimage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/update"
)

// Types of partitions.
const (
	FAT  = 0x0c // FAT32, which the firmware of a Raspberry Pi looks at
	EFI  = 0xef // FAT32 for the firmware of a PC
	Slot = 0xda // no file system that a PC would know
)

// Disk makes the image of a disk with one version, in slot A. See
// internal/update for the layout. The first partition gets the given files, and
// slotType is that of the other two.
func Disk(files []File, bootType, slotType byte, slot []byte) ([]byte, error) {
	var state [sector]byte
	(&update.State{Start: update.A}).Encode(state[:])
	files = append([]File{{"autoboot.txt", state[:]}}, files...)
	boot, places, err := FAT32("CAPYBARA", files, update.SlotStart-update.BootStart, 1)
	if err != nil {
		return nil, err
	}
	if places[0] != (update.StateSector-update.BootStart)*sector {
		return nil, errors.New("autoboot.txt is not where internal/update expects it")
	}
	if len(slot) > update.SlotSectors*sector {
		return nil, errors.New("the version is larger than its slot")
	}
	// The shell's files are ready. The kernel finds zeros where the volumes
	// belong and formats them for the size of the disk.
	disk := make(memory, update.DataStart*sector+9<<20)
	if result := fs.Format(disk[update.DataStart*sector:]); result != fs.OK {
		return nil, errors.New(result.String())
	}
	copy(disk[update.BootStart*sector:], boot)
	copy(disk[update.SlotStart*sector:], slot)
	binary.LittleEndian.PutUint32(disk[440:], block.CardSignature)
	for i, p := range []struct {
		kind       byte
		start, end int
	}{
		{bootType, update.BootStart, update.SlotStart},
		{slotType, update.SlotStart, update.SlotStart + update.SlotSectors},
		{slotType, update.SlotStart + update.SlotSectors, update.DataStart},
		{block.CardPartition, update.DataStart, len(disk) / sector},
	} {
		Partition(disk[446+16*i:][:16], p.kind, p.start, p.end-p.start)
	}
	disk[446] = 0x80 // bootable
	binary.LittleEndian.PutUint16(disk[510:], 0xaa55)
	return disk, nil
}

// Partition fills an entry of the MBR, with CHS at 255 heads and 63 sectors
// per track.
func Partition(entry []byte, kind byte, first, sectors int) {
	chs := func(p []byte, lba int) {
		c, h, s := lba/(255*63), lba/63%255, lba%63+1
		if c > 1023 {
			c, h, s = 1023, 254, 63
		}
		p[0], p[1], p[2] = byte(h), byte(s|c>>8<<6), byte(c)
	}
	chs(entry[1:], first)
	chs(entry[5:], first+sectors-1)
	entry[4] = kind
	binary.LittleEndian.PutUint32(entry[8:], uint32(first))
	binary.LittleEndian.PutUint32(entry[12:], uint32(sectors))
}

// Guests returns the bits for a list such as mola,timmy, which bootGuests in
// kernel/memory.go has.
func Guests(list string) (mask uint32, err error) {
	for name := range strings.SplitSeq(list, ",") {
		i := slices.Index([]string{"mola", "timmy"}, name)
		if i < 0 {
			return 0, fmt.Errorf("unknown guest %q", name)
		}
		mask |= 1 << i
	}
	return mask, nil
}

type memory []byte

func (m memory) Sectors() uint64 { return uint64(len(m) / sector) }
func (m memory) ReadOnly() bool  { return false }
func (m memory) Flush() bool     { return true }
func (m memory) Read(at uint64, dst []byte) bool {
	return block.Valid(m.Sectors(), at, len(dst)) && copy(dst, m[at*sector:]) == len(dst)
}
func (m memory) Write(at uint64, src []byte) bool {
	return block.Valid(m.Sectors(), at, len(src)) && copy(m[at*sector:], src) == len(src)
}

// Save publishes only complete files, including after an interrupted build. It
// leaves out zeros, most of a disk.
func Save(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".bootimage-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	zeros := make([]byte, 1<<20)
	for at := 0; at < len(data) && err == nil; at += len(zeros) {
		if part := data[at:min(at+len(zeros), len(data))]; !bytes.Equal(part, zeros[:len(part)]) {
			_, err = f.WriteAt(part, int64(at))
		}
	}
	if err == nil {
		err = f.Truncate(int64(len(data)))
	}
	if err == nil {
		err = f.Chmod(0o644)
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
