//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
)

// driveCommand shows the drives, or prepares one of them for Capybara.
func driveCommand(args []byte) {
	const usage = "usage: disk, disk test [/mnt/NAME] [MIB], disk mount DEVICE [ro], disk unmount DEVICE, disk label DEVICE NAME or disk format DEVICE\n"
	if op, more := shell.Word(args); string(op) == "test" {
		testDisk(more)
		return
	}
	op, name, confirm, ok := words3(args)
	switch {
	case ok && len(name) > 0 && (string(op) == "mount" && (len(confirm) == 0 || string(confirm) == "ro") || string(op) == "unmount" && len(confirm) == 0):
		mediaCommand(name, string(op) == "mount", len(confirm) != 0)
	case ok && string(op) == "label":
		labelDrive(name, confirm)
	case !ok || len(op) != 0 && (string(op) != "format" || len(name) == 0):
		commandError(usage)
	case len(op) == 0:
		if !listDrives() {
			printText("no disks\n")
		}
	default:
		formatDrive(name, confirm)
	}
}

// Changing a label changes only the short mount name. A UUID path stays
// usable after moving the disk between controllers or renaming it.
func labelDrive(name, label []byte) {
	u, hardware := wholeUnit(name)
	if !hardware {
		// A mount root selects one prepared filesystem. Never extend
		// this shortcut to format or whole-disk passthrough.
		key, rest := guest.SplitMount(name)
		if d := mountedStore(key); d != nil && len(rest) == 0 {
			u = d.unit
		}
	}
	switch {
	case u == nil || !u.volume.Mounted():
		commandError("error: select a prepared secondary disk with disk\n")
	case u.reserved || u.user() != nil:
		commandError("error: disk is in use\n")
	case lookupExternal(label, false) != nil:
		commandError("error: mount name already in use\n")
	case !fs.ValidLabel(label):
		commandError("usage: disk label DEVICE NAME (1-32 letters, digits, dots, dashes or underscores)\n")
	default:
		for i := range units {
			if other := &units[i]; other != u && other.usable() && string(other.mountName()) == string(label) {
				commandError("error: mount name already in use\n")
				return
			}
		}
		u.reserved = true
		err := u.volume.Identify(u.volume.UUID, label)
		u.reserved = false
		if err != fs.OK {
			printError(err)
			return
		}
		if old := u.mountName(); lookupMount(old, false) == &u.store {
			commandShell().Relabel(old, label)
		}
		u.setAlias()
		reportMount(&u.store)
	}
}

func reportMount(s *volumeStore) {
	if s.files == nil || !s.files.Mounted() {
		return
	}
	if key := s.key(false); lookupMount(key, false) == s {
		var path [len(guest.MountRoot) + fs.MaxLabel]byte
		printText("  ")
		printBytes(mountPoint(key, path[:]))
	} else if len(key) != 0 {
		printText("  duplicate mount name ")
		printBytes(key)
	} else {
		printText("  missing filesystem ID")
	}
	if id := s.key(true); id != nil {
		if lookupMount(id, true) != s {
			printText("  duplicate UUID ")
		} else {
			printText("  UUID ")
		}
		printBytes(id)
	}
	put('\n')
}

func formatDrive(name, confirm []byte) {
	if u, whole := wholeUnit(name); whole {
		switch {
		case u == nil:
			commandError("error: no such disk\n")
		case u.media[0] != nil:
			commandError("error: unmount external filesystems before formatting\n")
		case u.user() != nil || u.reserved:
			commandError("error: a guest uses the disk\n")
		default:
			u.reserved = true // no guest gets it now
			u.format(name, confirm)
			u.reserved = false
		}
		return
	}
	for i := 0; ; i++ {
		label, d := fixedDrive(i)
		switch {
		case label == "":
			commandError("error: no such disk\n")
			return
		case string(name) != label || d.Sectors() == 0:
			continue
		case d == drives.Device && volume.Mounted():
			commandError("error: the disk is in use\n")
		case label == "card":
			commandError("error: a card also has the boot files, so write an image to it on another computer\n")
		case mayErase(name, d, confirm) && prepareDrive(d, false):
			prepared = d
			printText("This is Capybara's disk from the next start on.\n")
		}
		return
	}
}

// prepared is a drive for the next start.
var prepared block.Device

func (u *unit) format(name, confirm []byte) {
	if u.ReadOnly() {
		commandError("error: the disk is write-protected\n")
		return
	}
	u.disk.Narrow(0)
	if !mayErase(name, u, confirm) {
		u.disk.Narrow(u.first)
		return
	}
	if u.volume.Mounted() {
		u.store.unmount()
		clear(bytesOf(uintptr(unsafe.Pointer(&u.volume)), unsafe.Sizeof(u.volume)))
		clear(bytesOf(uintptr(unsafe.Pointer(&u.store)), unsafe.Sizeof(u.store)))
	}
	u.first = 0
	// A USB disk replaces a card that is missing, wherever it was prepared.
	if !prepareDrive(u, volume.Mounted() && u.isFixed()) {
		return
	}
	var line eventLine
	u.mount(&line)
	printBytes(line.data[:line.n])
	put('\n')
	if u.volume.Mounted() {
		u.reserved = false
		reportMount(&u.store)
	}
	if needsDisk() {
		printText("On the next start it will be mounted at /.\n")
	}
}

// mayErase has a look at what would be lost, unless somebody has seen that
// already.
func mayErase(name []byte, d block.Device, confirm []byte) bool {
	if string(confirm) == "erase" {
		return true
	}
	if len(confirm) != 0 {
		commandError("usage: disk format NAME erase\n")
		return false
	}
	buffer := diskBuffer()
	if block.Blank(d, buffer) {
		return true
	}
	commandShell().Failed = true
	printBytes(name)
	printText(" has ")
	printNumber(d.Sectors() >> 11)
	printText(" MiB and is not empty")
	var parts [8]block.Part
	n := block.Parts(d, buffer, parts[:])
	if d.Read(0, buffer[:2*fs.BlockSize]) && fs.Signed(buffer) {
		printText(". It has files and volumes of Capybara.")
	} else if n != 0 {
		put(':')
	}
	put('\n')
	for _, p := range parts[:min(n, len(parts))] {
		printText("  ")
		if p.Sectors >= 2048 {
			printNumber(p.Sectors >> 11)
			printText(" MiB")
		} else {
			printNumber(p.Sectors >> 1)
			printText(" KiB")
		}
		if p.System != "" {
			printText("  ")
			printText(p.System)
		}
		put('\n')
	}
	if n > len(parts) {
		printText("  and more\n")
	}
	printText("Everything on it would be lost. If that is right: disk format ")
	printBytes(name)
	printText(" erase\n")
	return false
}

// prepareDrive makes a drive Capybara's, which may stay next to the main one.
func prepareDrive(d block.Device, beside bool) bool {
	type scratch struct {
		volume fs.Volume
		store  fs.Store
	}
	var _ [blockSize - unsafe.Sizeof(scratch{})]byte
	memory := frames.Block()
	if memory == 0 {
		commandError("error: not enough memory\n")
		return false
	}
	b := physicalMemory(memory, blockSize)
	clear(b)
	s := (*scratch)(unsafe.Pointer(&b[0]))
	s.volume.Beside = beside
	var seed [16]byte
	if !randomBytes(seed[:]) {
		commandError("error: cannot generate a filesystem UUID\n")
		frames.ReleaseBlock(memory)
		return false
	}
	s.volume.UUID = fs.NewUUID(seed)
	err := s.volume.Format(d)
	if err == fs.OK {
		err = s.store.Format(d)
	}
	frames.ReleaseBlock(memory)
	if err != fs.OK {
		printError(err)
		return false
	}
	return true
}

func (d *sharedDisk) tellErrors() {
	if d.errors != 0 {
		printText(", errors ")
		printNumber(uint64(d.errors))
		printText(", the last at sector ")
		printNumber(d.bad)
	}
}

// diskName is what the main disk is connected to.
func diskName() string {
	if mainUnit >= 0 {
		return units[mainUnit].kind.title
	}
	switch drives.Device {
	case &virtioBlock:
		return "VirtIO block"
	case &drive:
		return "NVMe"
	}
	return "SD card"
}

func listDrives() bool {
	some := false
	fill := func(name int) {
		some = true
		for range 8 - name {
			put(' ')
		}
	}
	for i := 0; ; i++ {
		name, d := fixedDrive(i)
		if name == "" {
			break
		}
		if d.Sectors() == 0 {
			continue
		}
		printText(name)
		fill(len(name))
		printNumber(d.Sectors() >> 11)
		switch {
		case d == drives.Device && volume.Mounted():
			printText(" MiB, Capybara's disk, in use")
			drives.tellErrors()
			put('\n')
		case d == prepared:
			printText(" MiB, Capybara's disk from the next start on\n")
		default:
			printText(" MiB, not in use\n")
		}
		if d == drives.Device && volume.Mounted() {
			reportMount(store)
		}
		describeDrive(d)
	}
	for i := range units {
		u := &units[i]
		if u.Device == nil {
			continue
		}
		printBytes(u.name())
		fill(len(u.name()))
		switch {
		case u.disk.Problem() != "":
			printText("not usable, ")
			printText(u.disk.Problem())
		case u.disk.Gone():
			printText("pulled out")
		case !u.ready:
			printText("not ready, or without a card")
		default:
			var line eventLine
			u.describe(&line)
			printBytes(line.data[:line.n])
			switch {
			case u.main:
				printText(", Capybara's disk, in use")
			case u.media[0] != nil:
				printText(", external filesystems mounted")
			case u.volume.Mounted():
				printText(", Capybara's")
			default:
				printText(", not Capybara's")
			}
			if u.main {
				drives.tellErrors()
			} else {
				u.tellErrors()
			}
		}
		if p := u.user(); p != nil {
			printText(", used by ")
			for _, ch := range p.name {
				if ch != 0 {
					put(ch)
				}
			}
		}
		put('\n')
		if u.routeSize != 0 {
			printText("  USB port ")
			printBytes(u.route[:u.routeSize])
			put('\n')
		}
		if u.main {
			reportMount(store)
		} else if u.usable() && !u.reserved && u.volume.Mounted() {
			reportMount(&u.store)
		} else if u.usable() && !u.reserved {
			u.reportMedia()
		}
	}
	return some
}
