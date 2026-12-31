//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/vm"
)

type processInfo struct {
	softFiles, hardFiles uint64
	auxv                 auxiliaryVector
	cwd                  int // directory number in the private WFS2 mount
	umask                uint32
	program              []byte
	programPath          [fs.MaxPath]byte
	programLen           int
}

// Threads share one mask. Both syscall paths exchange the whole word and
// file creation takes a single snapshot. Fork stops the other threads
// before copying processInfo, so the child gets an independent mask.
func (p *process) setUmask(mask uint64) uint64 {
	return uint64(swap32(uintptr(unsafe.Pointer(&p.umask)), uint32(mask)&0777))
}

func (p *process) maskMode(mode uint64) uint64 {
	return mode &^ uint64(load32(uintptr(unsafe.Pointer(&p.umask))))
}

// The trusted network utility is staged read-only for the life of the
// machine. Its last 16 bytes identify the public root bundle and give
// its decimal byte length. An offline or older build may have no bundle.
func rootCertificates() []byte {
	size := uint64(load32(bootToolSize))
	if size <= 16 || size > bootInfo-toolBase {
		return nil
	}
	data := physicalMemory(kernelPhysical(toolBase), size)
	end := size - 16
	if string(data[end:end+8]) != "CABUNDLE" {
		return nil
	}
	n := parseNumber(data[end+8:], end)
	if n == 0 {
		return nil
	}
	return data[end-n : end]
}

// Use the same list for lookup and getdents64. The final slot names
// the configured program, even when a descendant execs another file.
var virtualFiles = [...]string{
	"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom",
	"/dev/console", "/dev/tty", "/dev/ptmx", "/dev/kvm",
	"/proc/self/exe", "/proc/self/auxv", "/etc/passwd", "/etc/group",
	"/etc/hostname", "/etc/hosts", "/etc/resolv.conf",
	"/etc/ssl/certs/ca-certificates.crt", "/etc/terminfo/c/capybara", "",
}

func (p *process) virtualName(i int) []byte {
	path := virtualFiles[i]
	if path == "" {
		return p.app.path[:p.app.pathLen]
	}
	return unsafe.Slice(unsafe.StringData(path), len(path))
}

const procFD = "/proc/self/fd"

func underFD(path []byte) bool {
	return len(path) > len(procFD) && string(path[:len(procFD)+1]) == procFD+"/"
}

// A descriptor link is local to the caller. Never expose the special
// descriptors for raw volumes, or the storage name of an unlinked file.
func (p *process) fdTarget(path, buf []byte) (*description, []byte) {
	name := path[len(procFD)+1:]
	n := parseNumber(name, volumeBase-1)
	if len(name) == 0 || (n == 0 || name[0] == '0') && string(name) != "0" {
		return nil, nil
	}
	f := p.file(n)
	if f == nil {
		return nil, nil
	}
	switch f.kind {
	case hostFile, hostDir:
		return f, p.host.path(f)
	case regularFile, directoryFile, linkFile, socketNode:
		if f.id == 0 {
			buf[0] = '/'
			return f, buf[:1]
		}
		if d := p.app.disk; d != nil && !d.orphan[f.id] {
			if path, err := d.Path(f.id, buf); err == fs.OK {
				return f, path
			}
		}
		return f, buf[:copy(buf, "(deleted)")]
	case infoFile, executableFile, bundleFile, nullFile, randomFile, zeroFile, kvmFile:
		if f.id == len(virtualFiles) && p.hostShell() {
			return f, p.host.path(f)
		}
		return f, p.virtualName(f.id)
	case consoleFile:
		return f, buf[:copy(buf, "/dev/console")]
	case pipeFile, socketFile:
		prefix := "pipe:["
		if f.kind == socketFile {
			prefix = "socket:["
		}
		k := copy(buf, prefix)
		k += decimal(buf[k:], p.statData(f).ino)
		buf[k] = ']'
		return f, buf[:k+1]
	case epollFile:
		return f, buf[:copy(buf, "anon_inode:[eventpoll]")]
	case eventFile:
		return f, buf[:copy(buf, "anon_inode:[eventfd]")]
	case kvmVMFile:
		return f, buf[:copy(buf, "anon_inode:kvm-vm")]
	case kvmCPUFile:
		return f, buf[:copy(buf, "anon_inode:kvm-vcpu")]
	case kvmDeviceFile:
		return f, buf[:copy(buf, "anon_inode:kvm-device")]
	case memoryFile:
		n := copy(buf, "/memfd:")
		n += copy(buf[n:], f.data[:f.size])
		return f, buf[:n+copy(buf[n:], " (deleted)")]
	case ptyMaster:
		return f, buf[:copy(buf, "/dev/ptmx")]
	case ptySlave:
		n := copy(buf, ptyPath)
		return f, buf[:n+decimal(buf[n:], uint64(f.id))]
	case cardFile:
		if f.onlyGPU() {
			return f, buf[:copy(buf, renderPath)]
		}
		return f, buf[:copy(buf, cardPath)]
	case eventsFile:
		n := copy(buf, eventsPath)
		return f, buf[:n+decimal(buf[n:], uint64(f.id))]
	}
	return nil, nil
}

func decimal(dst []byte, value uint64) int {
	var digits [20]byte
	i := len(digits)
	for {
		i--
		digits[i] = '0' + byte(value%10)
		if value /= 10; value == 0 {
			return copy(dst, digits[i:])
		}
	}
}

// virtual returns the special files overlaid on an application's disk.
// Capture small files by value so a fork never leaves references into
// another process's kernel memory.
func (p *process) virtual(path []byte, f *description) bool {
	for i := range virtualFiles {
		if string(path) == string(p.virtualName(i)) {
			f.id = i
			return p.virtualFile(path, f)
		}
	}
	return p.findPTY(path, f) || p.findDisplay(path, f)
}

func (p *process) virtualFile(path []byte, f *description) bool {
	f.kind = infoFile
	switch string(path) {
	case "/dev/kvm":
		f.kind = kvmFile
		return p.canKVM()
	case "/dev/null":
		f.kind = nullFile
	case "/dev/zero":
		f.kind = zeroFile
	case "/dev/random", "/dev/urandom":
		f.kind = randomFile
	case "/dev/ptmx":
		f.kind, f.id = ptyMaster, -1
		return p.native()
	case "/dev/console", "/dev/tty":
		if string(path) == "/dev/tty" {
			if i := p.controlling(); i >= 0 {
				f.kind, f.id = ptySlave, i
				return true
			}
		}
		if !p.native() || p.hostShell() && !p.host.tty || string(path) == "/dev/tty" && p.sid != p.terminal().sid {
			return false
		}
		f.kind = consoleFile
	case "/proc/self/auxv":
		f.size = copy(f.data[:], unsafe.Slice((*byte)(unsafe.Pointer(&p.auxv[0])), len(p.auxv)*8))
	case "/etc/ssl/certs/ca-certificates.crt":
		f.kind, f.program = bundleFile, rootCertificates()
		return f.program != nil
	case "/etc/terminfo/c/capybara":
		if !p.hostShell() && !(p.native() && p.config.Console) {
			return false
		}
		f.kind, f.program = bundleFile, hostBytes(hostTerminfo)
	case "/etc/hosts":
		f.size = copy(f.data[:], "127.0.0.1 localhost\n")
	case "/etc/passwd":
		f.size = copy(f.data[:], "root:x:0:0:root:/:\n")
	case "/etc/group":
		f.size = copy(f.data[:], "root:x:0:\n")
	case "/etc/hostname":
		f.size = copy(f.data[:], hostName())
		f.size += copy(f.data[f.size:], "\n")
	case "/etc/resolv.conf":
		if !p.network.Up() {
			return false
		}
		server := p.network.DNS
		if server == 0 {
			server = network.DNS
		}
		n := copy(f.data[:], "nameserver ")
		for i := 24; i >= 0; i -= 8 {
			part := byte(server >> i)
			for unit := byte(100); unit != 0; unit /= 10 {
				if part >= unit || unit == 1 {
					f.data[n] = '0' + part/unit%10
					n++
				}
			}
			f.data[n] = '.'
			n++
		}
		f.data[n-1] = '\n'
		f.size = n
	case "/proc/self/exe":
		f.kind, f.image, f.program = executableFile, p.image, p.program
	default:
		f.kind, f.image, f.program = executableFile, p.app.image, p.app.program
	}
	return true
}

type fileStat struct {
	device                      uint64
	allocated                   uint64 // for a sparse volume
	sparse                      bool
	ino, mode, size             uint64
	character                   uint64 // st_rdev
	accessed, modified, changed uint64
}

// The resolver file is generated from DHCP. Keep mtime stable between
// reads but let resolvers notice a change in the nameserver.
var hostResolver struct {
	data    [32]byte
	changed uint64
}

func hostInfoTime(f *description) uint64 {
	if f.kind == executableFile {
		return timeClient.Built * 1e9
	}
	if f.id >= 0 && f.id < len(virtualFiles) {
		path := virtualFiles[f.id]
		if path == "/etc/resolv.conf" {
			var data [32]byte
			copy(data[:], f.data[:f.size])
			if data != hostResolver.data {
				hostResolver.data, hostResolver.changed = data, fileTime()
			}
			return hostResolver.changed
		}
		if len(path) > 5 && path[:5] == "/etc/" {
			return timeClient.Built * 1e9
		}
	}
	return volume.MountedAt()
}

func (p *process) statData(f *description) fileStat {
	st := fileStat{ino: uint64(fs.MaxFiles + 2 + f.kind), mode: 0020666}
	if f.kind == infoFile || f.kind == executableFile || f.kind == bundleFile || f.kind == zeroFile || f.kind == randomFile || f.kind == nullFile {
		st.ino = uint64(fs.MaxFiles + 64 + f.id)
	}
	switch f.kind {
	case directoryFile, regularFile, linkFile, socketNode:
		if f.id == 0 {
			return fileStat{ino: 1, mode: 0040755}
		}
		d := p.app.disk
		e, _ := d.Entry(f.id)
		st.ino, st.size = uint64(f.id+1), e.Size
		st.mode, _ = d.Attributes(f.id)
		st.accessed, st.modified, st.changed = d.Times(f.id)
		if e.Directory {
			st.mode |= 0040000
		} else if f.kind == linkFile {
			st.mode |= 0120000
		} else if f.kind == socketNode {
			st.mode |= 0140000
		} else {
			st.mode |= 0100000
		}
	case infoFile:
		st.mode, st.size = 0100444, uint64(f.size)
		if p.hostShell() {
			break
		}
		// Go uses mtime to notice changed resolver configuration.
		for _, ch := range f.data[:f.size] {
			st.modified = (st.modified*31 + uint64(ch)) & 0xffffff
		}
		st.modified *= 1e9
		st.accessed, st.changed = st.modified, st.modified
	case bundleFile:
		st.mode, st.size = 0100444, uint64(len(f.program))
	case executableFile:
		st.mode, st.size = 0100555, uint64(len(f.program))
	case pipeFile:
		st.mode = 0010600
		st.ino = uint64(fs.MaxFiles + 512 + f.id)
	case socketFile:
		st.mode = 0140600
		st.ino = uint64(fs.MaxFiles + 1024 + f.id)
	case memoryFile:
		st.mode, st.size = 0100777, p.app.shared[f.id].size
		st.ino = uint64(fs.MaxFiles + 2048 + f.id)
	case ptyMaster:
		st.character = 5<<8 | 2
	case ptySlave:
		st.mode, st.character = 0020620, 136<<8|uint64(f.id)
		st.ino = uint64(fs.MaxFiles + 3072 + f.id)
	case cardFile:
		st.mode, st.character = 0020660, 226<<8
		if f.onlyGPU() {
			st.character += cardRender
		}
	case eventsFile:
		st.mode, st.character = 0020660, 13<<8|64+uint64(f.id)
		st.ino = uint64(fs.MaxFiles + 3200 + f.id)
	}
	if p.hostShell() && f.id == len(virtualFiles) && (f.kind == executableFile || f.kind == bundleFile) {
		st.device, st.ino = 1, hostHash(p.host.path(f))
		st.sparse = true
	}
	if p.hostShell() {
		st = st.dated(hostInfoTime(f))
	}
	return st
}

func putFileTime(dst []uint64, ns uint64) {
	sec, nsec := int64(ns)/1e9, int64(ns)%1e9
	if nsec < 0 {
		sec--
		nsec += 1e9
	}
	dst[0], dst[1] = uint64(sec), uint64(nsec)
}

func (p *process) putStat(call uint64, st fileStat, addr uint64) uint64 {
	dev := uint64(p.app.scope)
	if st.device != 0 {
		dev = st.device
	}
	blocks := (st.size + 511) / 512
	if st.sparse {
		blocks = st.allocated / 512
	}
	if call == 291 { // statx has the same 256-byte layout on both CPUs.
		b := p.words(addr, 32, vm.Write)
		if b == nil {
			return badAddress
		}
		clear(b)
		b[0] = 0x7ff | vm.Page<<32  // STATX_BASIC_STATS, stx_blksize
		b[2], b[3] = 1, st.mode<<32 // nlink, uid and gid 0, mode
		b[4], b[5], b[6] = st.ino, st.size, blocks
		putFileTime(b[8:], st.accessed)
		putFileTime(b[12:], st.changed)
		putFileTime(b[14:], st.modified)
		// Decode the same 32-bit device number that stat reports.
		major, minor := dev>>8&0xfff, dev&0xff|dev>>12&0xfff00
		b[17] = major | minor<<32
		b[16] = st.character>>8 | st.character&0xff<<32
		return 0
	}
	b := p.words(addr, statWords, vm.Write)
	if b == nil {
		return badAddress
	}
	clear(b)
	b[0], b[1] = dev, st.ino
	setStatMode(b, st.mode)
	b[statDevice] = st.character
	b[6], b[7], b[8] = st.size, vm.Page, blocks
	putFileTime(b[9:], st.accessed)
	putFileTime(b[11:], st.modified)
	putFileTime(b[13:], st.changed)
	return 0
}
