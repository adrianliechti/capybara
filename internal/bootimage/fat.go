// Package bootimage builds the disks that a Raspberry Pi and a PC start from,
// for the tools in cmd.
package bootimage

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/adrianliechti/capybara/internal/block"
)

// A File has a path of simple ASCII 8.3 names.
type File struct {
	Name string
	Data []byte
}

func shortName(name string) (string, error) {
	stem, ext, _ := strings.Cut(name, ".")
	if len(stem) == 0 || len(stem) > 8 || len(ext) > 3 || strings.HasSuffix(name, ".") {
		return "", fmt.Errorf("invalid boot file %q", name)
	}
	for _, c := range stem + ext {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return "", fmt.Errorf("invalid boot file name %q", name)
		}
	}
	return strings.ToUpper(fmt.Sprintf("%-8s%-3s", stem, ext)), nil
}

const sector = block.SectorSize

// FAT32 returns a file system for a partition of a number of sectors, up to the
// last cluster in use, and the byte at which each file starts in it. The files
// are in clusters next to each other, from the third on. The size of a cluster
// has to keep their count above FAT32's minimum of 65,525.
func FAT32(label string, files []File, sectors, perCluster int) ([]byte, []int, error) {
	const (
		reserved = 32
		first    = 2 // cluster, of the root directory
	)
	fatSectors := ((sectors-reserved)/perCluster + 2 + sector/4 - 1) / (sector / 4)
	root := reserved + 2*fatSectors
	clusters := (sectors - root) / perCluster
	if clusters < 65525 || clusters >= 0x0ffffff5 {
		return nil, nil, fmt.Errorf("a FAT32 partition cannot have %d clusters", clusters)
	}
	cluster := perCluster * sector
	le := binary.LittleEndian
	part := make([]byte, root*sector)
	label = fmt.Sprintf("%-11.11s", label)

	boot := part[:sector]
	copy(boot, "\xeb\x58\x90MSDOS5.0")
	le.PutUint16(boot[11:], sector)
	boot[13] = byte(perCluster)
	le.PutUint16(boot[14:], reserved)
	boot[16], boot[21] = 2, 0xf8
	le.PutUint16(boot[24:], 63)
	le.PutUint16(boot[26:], 255)
	le.PutUint32(boot[32:], uint32(sectors))
	le.PutUint32(boot[36:], uint32(fatSectors))
	le.PutUint32(boot[44:], first)
	le.PutUint16(boot[48:], 1) // FSInfo
	le.PutUint16(boot[50:], 6) // backup boot sector
	boot[64], boot[66] = 0x80, 0x29
	le.PutUint32(boot[67:], block.CardSignature)
	copy(boot[71:], label+"FAT32   ")
	le.PutUint16(boot[510:], 0xaa55)

	fat := part[reserved*sector:][:fatSectors*sector]
	le.PutUint32(fat[0:], 0x0ffffff8)
	le.PutUint32(fat[4:], 0x0fffffff)
	next := first
	// store puts data into the next clusters.
	store := func(data []byte) (int, error) {
		at, count := next, (len(data)+cluster-1)/cluster
		if next += count; next > clusters+2 {
			return 0, fmt.Errorf("the files need %d MiB, and the partition has %d MiB", len(part)>>20+len(data)>>20, sectors>>11)
		}
		for i := at; i < next-1; i++ {
			le.PutUint32(fat[i*4:], uint32(i+1))
		}
		le.PutUint32(fat[(next-1)*4:], 0x0fffffff)
		part = append(append(part, data...), make([]byte, count*cluster-len(data))...)
		fat = part[reserved*sector:][:fatSectors*sector]
		return at, nil
	}
	place := func(at int) int { return root*sector + (at-first)*cluster }
	names := map[string]bool{}
	type directory struct{ at, used int }
	// enter adds a file or a directory to another one.
	enter := func(dir *directory, name string, attributes byte, at, size int) error {
		if dir.used == cluster/32 {
			return fmt.Errorf("a boot directory is full")
		}
		entry := part[place(dir.at)+32*dir.used:][:32]
		dir.used++
		copy(entry, name)
		entry[11], entry[12] = attributes, 0x18 // lowercase base and extension
		le.PutUint16(entry[16:], 33)            // 1980-01-01 for reproducible images
		le.PutUint16(entry[18:], 33)
		le.PutUint16(entry[24:], 33)
		le.PutUint16(entry[20:], uint16(at>>16))
		le.PutUint16(entry[26:], uint16(at))
		le.PutUint32(entry[28:], uint32(size))
		return nil
	}
	if _, err := store(make([]byte, cluster)); err != nil {
		return nil, nil, err
	}
	directories := map[string]*directory{"": {at: first, used: 1}}
	copy(part[place(first):], label)
	part[place(first)+11] = 8
	var places []int
	for _, file := range files {
		if len(file.Data) == 0 {
			return nil, nil, fmt.Errorf("the boot file %q is empty", file.Name)
		}
		path, dir := "", directories[""]
		elements := strings.Split(file.Name, "/")
		for i, element := range elements {
			name, err := shortName(element)
			if err != nil {
				return nil, nil, err
			}
			path += "/" + name
			known := directories[path]
			if i == len(elements)-1 {
				if names[path] || known != nil {
					return nil, nil, fmt.Errorf("duplicate boot file %q", file.Name)
				}
				names[path] = true
				at, err := store(file.Data)
				if err == nil {
					err = enter(dir, name, 0x20, at, len(file.Data))
				}
				if err != nil {
					return nil, nil, err
				}
				places = append(places, place(at))
				break
			}
			if names[path] {
				return nil, nil, fmt.Errorf("duplicate boot file %q", file.Name)
			}
			if known == nil {
				at, err := store(make([]byte, cluster))
				if err == nil {
					err = enter(dir, name, 0x10, at, 0)
				}
				if err != nil {
					return nil, nil, err
				}
				known = &directory{at: at}
				directories[path] = known
				parent := dir.at
				if parent == first {
					parent = 0
				}
				enter(known, ".          ", 0x10, at, 0)
				enter(known, "..         ", 0x10, parent, 0)
			}
			dir = known
		}
	}
	copy(part[(reserved+fatSectors)*sector:], fat)
	boot = part[:sector]
	info := part[sector:][:sector]
	le.PutUint32(info, 0x41615252)
	le.PutUint32(info[484:], 0x61417272)
	le.PutUint32(info[488:], uint32(clusters+2-next))
	if next == clusters+2 {
		le.PutUint32(info[492:], 0xffffffff)
	} else {
		le.PutUint32(info[492:], uint32(next))
	}
	le.PutUint32(info[508:], 0xaa550000)
	copy(part[6*sector:], boot)
	copy(part[7*sector:], info)
	return part, places, nil
}
