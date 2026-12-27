// Package hostboot unpacks the optional static ARM64 tools shipped alongside
// the guest launcher. The loader supplies exactly the same bytes on Pi and virt.
// Plain launcher ELFs remain valid for cards built without the extra tools.
package hostboot

import "github.com/adrianliechti/capybara/internal/checksum"

const (
	Magic     = "CAPYBIN1"
	Header    = len(Magic) + 4*len(Images{}) + 4
	blockSize = 8 << 20 // lz4 -l (legacy format)
)

// Order is part of the boot format. Index zero belongs to Mola and Timmy.
// No program may be looked up in files uploaded to a running system.
var Names = [...]string{"guests", "zsh", "coreutils", "grep", "sed", "awk", "tar", "find", "xargs"}

// Management names are served by the existing Go tool in the boot image.
var Management = [...]string{"system", "help", "mola", "timmy"}

// Applets is used by both the cross build and the kernel's /bin.
var Applets = [...]string{
	"ls", "cat", "wc", "sha256sum", "printenv", "pwd", "cp", "mv", "rm", "touch", "mkdir", "rmdir",
	"head", "tail", "stat", "df", "du", "sort", "uniq", "tr", "cut", "paste", "tee", "printf", "echo",
	"basename", "dirname", "realpath", "readlink", "id", "whoami", "uname", "date", "chmod",
}

type Images [len(Names)][]byte

func word(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func Packed(src []byte) bool {
	return len(src) >= len(Magic) && string(src[:len(Magic)]) == Magic
}

// Unpack uses the end of arena for scratch space before RAM is handed to the
// frame allocator. Only the returned prefix needs to remain reserved.
func Unpack(arena []byte, n int) (Images, int) {
	if n < Header+4 || n > len(arena) || !Packed(arena) || word(arena[Header:]) != 0x184c2102 {
		return Images{}, 0
	}
	var images Images
	total := 0
	for i := range images {
		size := int(word(arena[len(Magic)+4*i:]))
		if size <= 0 || size > len(arena)-n-total {
			return Images{}, 0
		}
		images[i] = arena[total : total+size : total+size]
		total += size
	}
	var crc checksum.CRC32
	crc.Init(checksum.IEEE)
	sum := crc.Update(0, arena[:Header-4])
	want := word(arena[Header-4:])
	src := arena[len(arena)-n+Header+4:]
	copy(src, arena[Header+4:n])
	for dst := arena[:total]; len(dst) != 0; {
		if len(src) < 4 {
			return Images{}, 0
		}
		k := int(word(src))
		end := min(len(dst), blockSize)
		if k <= 0 || k > len(src)-4 || !decode(dst[:end], src[4:4+k]) {
			return Images{}, 0
		}
		src, dst = src[4+k:], dst[end:]
	}
	if len(src) != 0 || crc.Update(sum, arena[:total]) != want {
		return Images{}, 0
	}
	return images, total
}

func length(src []byte, n int) ([]byte, int) {
	if n == 15 {
		for {
			if len(src) == 0 {
				return nil, -1
			}
			m := int(src[0])
			src = src[1:]
			n += m
			if m < 255 {
				break
			}
		}
	}
	return src, n
}

// Each LZ4 block starts a fresh dictionary. A match may repeat the bytes
// it just wrote. Check output and input lengths before every access.
func decode(dst, src []byte) bool {
	at := 0
	for len(src) > 0 {
		token := int(src[0])
		rest, count := length(src[1:], token>>4)
		if count < 0 || count > len(rest) || count > len(dst)-at {
			return false
		}
		copy(dst[at:], rest[:count])
		src, at = rest[count:], at+count
		if len(src) == 0 {
			return at == len(dst)
		}
		if len(src) < 2 {
			return false
		}
		offset := int(src[0]) | int(src[1])<<8
		src, count = length(src[2:], token&15)
		if offset == 0 || offset > at || count < 0 || count+4 > len(dst)-at {
			return false
		}
		for end := at + count + 4; at < end; at++ {
			dst[at] = dst[at-offset]
		}
	}
	return false
}
