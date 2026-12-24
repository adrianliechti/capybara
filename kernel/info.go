//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Two small read-only files for standard Go programs. These are kernel
// snapshots, with no path lookup on the disk or the host.
const (
	infoBase = 5
)

type infoFile struct {
	data []byte
	pos  int
}

type processInfo struct {
	auxv  [14]uint64
	dns   [32]byte
	files [socketBase - infoBase]infoFile
}

func (p *process) infoData(path uint64) []byte {
	const aux = "/proc/self/auxv\x00"
	const dns = "/etc/resolv.conf\x00"
	if string(p.user(path, uint64(len(aux)), vm.Read)) == aux {
		return unsafe.Slice((*byte)(unsafe.Pointer(&p.auxv[0])), len(p.auxv)*8)
	}
	if p.network.Up() && string(p.user(path, uint64(len(dns)), vm.Read)) == dns {
		server := p.network.DNS
		if server == 0 { // as with a fixed address
			server = network.DNS
		}
		n := copy(p.dns[:], "nameserver ")
		for i := 24; i >= 0; i -= 8 {
			part := byte(server >> i)
			for unit := byte(100); unit != 0; unit /= 10 {
				if part >= unit || unit == 1 {
					p.dns[n] = '0' + part/unit%10
					n++
				}
			}
			p.dns[n] = '.'
			n++
		}
		p.dns[n-1] = '\n'
		return p.dns[:n]
	}
	return nil
}

func (p *process) openInfo(path, flags uint64) uint64 {
	data := p.infoData(path)
	if data == nil {
		return noEntry
	}
	if flags&(3|0x40|0x200) != 0 { // write, create, truncate
		return ^uint64(29) // EROFS
	}
	for i := range p.files {
		if p.files[i].data == nil {
			p.files[i] = infoFile{data: data}
			return uint64(infoBase + i)
		}
	}
	return ^uint64(23) // EMFILE
}

func (p *process) info(fd uint64) *infoFile {
	if fd >= infoBase && fd < socketBase && p.files[fd-infoBase].data != nil {
		return &p.files[fd-infoBase]
	}
	return nil
}

func (p *process) readInfo(f *infoFile, addr, count uint64) uint64 {
	left := f.data[f.pos:]
	n := min(count, uint64(len(left)))
	if n == 0 {
		return 0
	}
	dst := p.user(addr, n, vm.Write)
	if dst == nil {
		return badAddress
	}
	f.pos += copy(dst, left)
	return n
}

func (p *process) statInfo(data []byte, addr uint64) uint64 {
	if data == nil {
		return noEntry
	}
	err := p.stat(uint64(len(data)), addr)
	if st := p.words(addr, statWords, vm.Write); err == 0 && st != nil {
		// Go reads resolv.conf again when its time of change is another.
		for _, ch := range data {
			st[11] = st[11]*31&0xffffff + uint64(ch)
		}
	}
	return err
}

func (p *process) stat(size, addr uint64) uint64 {
	st := p.words(addr, statWords, vm.Write)
	if st == nil {
		return badAddress
	}
	clear(st)
	st[1] = size
	setStatMode(st)
	st[6], st[7], st[8] = size, vm.Page, 1
	return 0
}
