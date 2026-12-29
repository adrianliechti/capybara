//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/media"
)

// Each mount, including its transfer buffers, fits in one frame. The unit
// owns these frames until removal or an explicit return to passthrough.
const mediaPerUnit = 8

type external struct {
	media.Volume
	frame    uint64
	instance uint32
	mounted  uint64
	index    int // same slot as externalAt, distinct from the WFS2 mounts
	alias    [fs.MaxLabel]byte
}

var lastMediaInstance uint32

var _ [blockSize - unsafe.Sizeof(external{})]byte

func (m *external) key(uuid bool) []byte {
	if uuid {
		return m.ID()
	}
	if name := m.Label(); len(name) != 0 {
		return name
	}
	n := 0
	for n < len(m.alias) && m.alias[n] != 0 {
		n++
	}
	return m.alias[:n]
}

func (u *unit) mountMedia(ro, automatic bool) fs.Result {
	var parts [mediaPerUnit]media.Partition
	logical := uint64(block.SectorSize)
	if !u.isFixed() {
		logical = u.stick.LogicalSectorSize()
	}
	n, r := media.Partitions(&u.sharedDisk, logical, diskBuffer(), parts[:])
	if r != fs.OK {
		return r
	}
	used := 0
	for _, part := range parts[:n] {
		for slot := 0; ; {
			if used == len(u.media) {
				return fs.Full
			}
			memory := frames.Block()
			if memory == 0 {
				return fs.NoSpace
			}
			b := physicalMemory(memory, blockSize)
			clear(b)
			m := (*external)(unsafe.Pointer(&b[0]))
			m.frame = memory
			why := m.MountFrom(&u.sharedDisk, part.Part, ro || part.ReadOnly || automatic && part.System == "APFS", slot)
			slot = m.NextVolume()
			if why != fs.OK {
				frames.ReleaseBlock(memory)
				if r == fs.OK {
					r = why
				}
			} else {
				if len(m.Label()) == 0 {
					if id := m.ID(); len(id) > 0 {
						copy(m.alias[:], "disk-")
						copy(m.alias[5:], id[:min(len(id), 16)])
					} else {
						j := copy(m.alias[:], u.name())
						m.alias[j], m.alias[j+1] = '-', byte('1'+used)
					}
				}
				lastMediaInstance++
				if lastMediaInstance == 0 {
					lastMediaInstance++
				}
				m.instance = lastMediaInstance
				m.mounted = fileTime()
				m.OnMove = mediaMoved
				for i := range units {
					if u == &units[i] {
						m.index = 1 + len(units) + i*mediaPerUnit + used
						break
					}
				}
				u.media[used] = m
				used++
			}
			if slot == 0 {
				break
			}
		}
	}
	return r
}

func (u *unit) releaseMedia() {
	for i, m := range u.media {
		if m == nil {
			break
		}
		u.media[i] = nil
		frames.ReleaseBlock(m.frame)
	}
}

func (u *unit) mediaSummary(line *eventLine) {
	for i, m := range u.media {
		if m == nil {
			break
		}
		if i != 0 {
			line.text(", ")
		}
		line.text(m.System())
		line.text(" mounted")
		if m.ReadOnly() {
			line.text(" read-only")
		}
		if m.Damaged() {
			line.text(" (I/O or filesystem error)")
			line.warning = true
		}
		if key := m.key(false); lookupExternal(key, false) == m {
			line.text(" at /mnt/")
			line.bytes(key)
		} else if id := m.ID(); lookupExternal(id, true) == m {
			line.text(" at /mnt/by-uuid/")
			line.bytes(id)
		} else {
			line.text(" (ambiguous, see disk)")
			line.warning = true
		}
	}
}

func (u *unit) reportMedia() {
	for _, m := range u.media {
		if m == nil {
			break
		}
		printText("  ")
		printText(m.System())
		printText("  ")
		printNumber(m.Part().Sectors >> 11)
		printText(" MiB")
		if m.ReadOnly() {
			printText(" read-only")
		}
		if m.Damaged() {
			printText(" (I/O or filesystem error)")
		}
		if key := m.key(false); lookupExternal(key, false) == m {
			printText("  /mnt/")
			printBytes(key)
		} else {
			printText("  duplicate mount name ")
			printBytes(key)
		}
		if id := m.ID(); len(id) != 0 {
			if lookupExternal(id, true) != m {
				printText("  duplicate UUID ")
			} else {
				printText("  UUID ")
			}
			printBytes(id)
		}
		put('\n')
	}
}

func mediaCommand(name []byte, mount, ro bool) {
	u, _ := wholeUnit(name)
	switch {
	case u == nil:
		commandError("error: no such secondary disk\n")
	case u.reserved || u.user() != nil || u.busy:
		commandError("error: disk is in use\n")
	case u.volume.Mounted() || u.first != 0:
		commandError("error: select an external filesystem disk\n")
	case !mount && u.media[0] == nil:
		commandError("error: no external filesystem mounted\n")
	case !mount:
		// Every successful operation already ended with a flush.
		u.releaseMedia()
		printBytes(name)
		printText(" unmounted\n")
	case u.media[0] != nil:
		commandError("error: unmount the disk first\n")
	default:
		u.reserved = true
		r := u.mountMedia(ro, false)
		u.reserved = false
		u.reportMedia()
		if r != fs.OK {
			printError(r)
		}
	}
}

func mountCount() int { return 1 + len(units)*(1+mediaPerUnit) }

func externalAt(i int) *external {
	i -= len(units) + 1
	if i < 0 || i >= len(units)*mediaPerUnit {
		return nil
	}
	u := &units[i/mediaPerUnit]
	if !u.usable() || u.reserved {
		return nil
	}
	return u.media[i%mediaPerUnit]
}

func lookupExternal(key []byte, uuid bool) *external {
	_, m := lookupAny(key, uuid)
	return m
}

func externalMount(name []byte) (*external, []byte) {
	key, path := guest.SplitMount(name)
	if len(key) == 0 || string(key) == "/" {
		return nil, nil
	}
	uuid := len(key) > len(guest.ByUUID) && string(key[:len(guest.ByUUID)]) == guest.ByUUID
	if uuid {
		key = key[len(guest.ByUUID):]
	}
	return lookupExternal(key, uuid), path
}

func externalPath(name []byte) (*media.Volume, []byte) {
	if m, path := externalMount(name); m != nil {
		return &m.Volume, path
	}
	return nil, nil
}
