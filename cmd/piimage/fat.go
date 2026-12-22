package main

import (
	"encoding/binary"
	"fmt"
	"strings"
)

type bootFile struct {
	name string
	data []byte
}

// The boot manifest uses only simple ASCII 8.3 names. Reject collisions
// before writing directory entries, including names that differ only by case.
func shortNames(files []bootFile) ([]string, error) {
	if len(files) > 15 {
		return nil, fmt.Errorf("boot directory full")
	}
	names := make([]string, len(files))
	for i, file := range files {
		stem, ext, _ := strings.Cut(file.name, ".")
		if len(stem) == 0 || len(stem) > 8 || len(ext) == 0 || len(ext) > 3 || len(file.data) == 0 {
			return nil, fmt.Errorf("invalid boot file %q", file.name)
		}
		for _, c := range stem + ext {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
				return nil, fmt.Errorf("invalid boot file name %q", file.name)
			}
		}
		names[i] = strings.ToUpper(fmt.Sprintf("%-8s%-3s", stem, ext))
		for _, prev := range names[:i] {
			if prev == names[i] {
				return nil, fmt.Errorf("duplicate boot file %q", file.name)
			}
		}
	}
	return names, nil
}

// Fixed 64 MiB MBR disk, one FAT32 partition at 1 MiB. One sector per
// cluster keeps the cluster count above the FAT32 minimum of 65,525.
// Only the short names in the boot manifest are needed.
func fat32(files []bootFile) ([]byte, error) {
	const (
		sector     = 512
		first      = 2048
		total      = (64 << 20) / sector
		reserved   = 32
		fatSectors = 993
		fatStart   = first + reserved
		root       = fatStart + 2*fatSectors
		clusters   = total - root
	)
	names, err := shortNames(files)
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	disk := make([]byte, total*sector)
	le.PutUint32(disk[440:], 0x50493201)
	part := disk[446:462]
	// Bootable FAT32 LBA, with CHS at 255 heads and 63 sectors per track.
	copy(part, []byte{0x80, 32, 33, 0, 0x0c, 40, 32, 8})
	le.PutUint32(part[8:], first)
	le.PutUint32(part[12:], total-first)
	le.PutUint16(disk[510:], 0xaa55)

	boot := disk[first*sector:][:sector]
	copy(boot, "\xeb\x58\x90MSDOS5.0")
	le.PutUint16(boot[11:], sector)
	boot[13] = 1
	le.PutUint16(boot[14:], reserved)
	boot[16], boot[21] = 2, 0xf8
	le.PutUint16(boot[24:], 63)
	le.PutUint16(boot[26:], 255)
	le.PutUint32(boot[28:], first)
	le.PutUint32(boot[32:], total-first)
	le.PutUint32(boot[36:], fatSectors)
	le.PutUint32(boot[44:], 2) // root directory
	le.PutUint16(boot[48:], 1) // FSInfo
	le.PutUint16(boot[50:], 6) // backup boot sector
	boot[64], boot[66] = 0x80, 0x29
	le.PutUint32(boot[67:], 0x50493201)
	const label = "CAPYBARA   "
	copy(boot[71:], label+"FAT32   ")
	le.PutUint16(boot[510:], 0xaa55)

	fat := disk[fatStart*sector:][:fatSectors*sector]
	le.PutUint32(fat[0:], 0x0ffffff8)
	le.PutUint32(fat[4:], 0x0fffffff)
	le.PutUint32(fat[8:], 0x0fffffff)
	dir := disk[root*sector:][:sector]
	copy(dir, label)
	dir[11] = 8
	next := 3
	for i, file := range files {
		count := (len(file.data) + sector - 1) / sector
		if next+count > clusters+2 {
			return nil, fmt.Errorf("%s exceeds the boot partition", file.name)
		}
		entry := dir[(i+1)*32:][:32]
		copy(entry, names[i])
		entry[11], entry[12] = 0x20, 0x18 // archive, lowercase base and extension
		le.PutUint16(entry[16:], 33)      // 1980-01-01 for reproducible images
		le.PutUint16(entry[18:], 33)
		le.PutUint16(entry[24:], 33)
		le.PutUint16(entry[20:], uint16(next>>16))
		le.PutUint16(entry[26:], uint16(next))
		le.PutUint32(entry[28:], uint32(len(file.data)))
		copy(disk[(root+next-2)*sector:], file.data)
		for last := next + count - 1; next < last; next++ {
			le.PutUint32(fat[next*4:], uint32(next+1))
		}
		le.PutUint32(fat[next*4:], 0x0fffffff)
		next++
	}
	copy(disk[(fatStart+fatSectors)*sector:], fat)
	info := disk[(first+1)*sector:][:sector]
	le.PutUint32(info, 0x41615252)
	le.PutUint32(info[484:], 0x61417272)
	le.PutUint32(info[488:], uint32(clusters+2-next))
	if next == clusters+2 {
		le.PutUint32(info[492:], 0xffffffff)
	} else {
		le.PutUint32(info[492:], uint32(next))
	}
	le.PutUint32(info[508:], 0xaa550000)
	copy(disk[(first+6)*sector:], boot)
	copy(disk[(first+7)*sector:], info)
	return disk, nil
}
