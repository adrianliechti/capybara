//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// MAP_SHARED | MAP_ANONYMOUS shares a sparse set of pages across a fork.
// A separate tree lets either process fault in the first copy of a page,
// even after the other has split its mapping or thrown away a translation.
// The family pays for the tree and pages once. Entries are plain physical
// addresses, never translation descriptors.
type sharedMemory struct {
	account  *application
	users    int
	root     uint64
	key      uint64 // range of futex keys above all user addresses
	file     bool   // memfd_create, with a size and seals
	size     uint64
	seals    uint32
	object   uint32 // of the GPU, which knows the pages
	uncached bool   // the GPU does not see the caches
}

func (p *process) mapShared(addr, length, prot, flags uint64) uint64 {
	if length == 0 || prot > 7 {
		return invalid
	}
	size := vm.Length(length)
	s := p.newShared(size)
	if s == nil {
		return noMemory
	}
	at := p.mapBacked(addr, size, prot, flags, fileMapping{shared: s})
	if int64(at) < 0 {
		s.release()
	}
	return at
}

// A shared object can also outlive any particular mapping, for instance
// the kvm_run page retained by a vCPU.
func (p *process) newShared(size uint64) *sharedMemory {
	key := max(p.app.nextKey, uint64(vm.Limit))
	if size == 0 || key+size < key {
		return nil
	}
	for i := range p.app.shared {
		s := &p.app.shared[i]
		if s.users != 0 {
			continue
		}
		*s = sharedMemory{account: p.app, users: 1, key: key}
		p.app.nextKey = key + size
		return s
	}
	return nil
}

// peek returns the page at an offset without allocating it.
func (s *sharedMemory) peek(offset uint64) uintptr {
	entry := s.root
	for shift := 39; entry != 0 && shift >= 12; shift -= 9 {
		entry = pageTable(uintptr(entry))[offset>>shift&511]
	}
	return uintptr(entry)
}

func (s *sharedMemory) page(offset, limit uint64) uintptr {
	entry := &s.root
	for shift := 39; ; shift -= 9 {
		if *entry == 0 {
			if s.account.charged+pageSize > limit {
				return 0
			}
			*entry = frames.Page()
			if *entry == 0 {
				return 0
			}
			zeroPage(direct(uintptr(*entry)))
			s.account.charged += pageSize
		}
		if shift < 12 {
			return uintptr(*entry)
		}
		entry = &pageTable(uintptr(*entry))[offset>>shift&511]
	}
}

func (s *sharedMemory) release() {
	if s.users--; s.users == 0 && s.object != 0 {
		cards.gpu.forget(s)
		s.object = 0
	}
	if s.users == 0 && s.root != 0 {
		s.free(s.root, 39)
		s.root = 0
	}
}

func (s *sharedMemory) free(addr uint64, shift int) {
	if shift >= 12 {
		for _, child := range pageTable(uintptr(addr)) {
			if child != 0 {
				s.free(child, shift-9)
			}
		}
	}
	if !frames.ReleasePage(addr) {
		panicText("released an unused shared page")
	}
	s.account.charged -= pageSize
}

// Files in memory. They are what programs pass each other for a window's
// pixels: any number of processes in the family can map the same object.
// Its pages live until the last descriptor and the last mapping are gone.
const (
	maxMemoryFile = 1 << 36

	sealSeal   = 1
	sealShrink = 2
	sealGrow   = 4
	sealWrite  = 8 | 16 // now and in future mappings
)

func (p *process) memfd(name, flags uint64) uint64 {
	const cloexec, allowSealing, noExec, exec = 1, 2, 8, 16
	if flags&^(cloexec|allowSealing|noExec|exec) != 0 {
		return invalid
	}
	var text [250]byte
	n, err := p.userString(name, text[:])
	if err != 0 {
		if err == longName {
			return invalid
		}
		return err
	}
	s := p.newShared(maxMemoryFile)
	if s == nil {
		return noMemory
	}
	s.file = true
	if flags&allowSealing == 0 {
		s.seals = sealSeal
	}
	mode := uint64(2)
	if flags&cloexec != 0 {
		mode |= closeOnExec
	}
	i := int((uintptr(unsafe.Pointer(s)) - uintptr(unsafe.Pointer(&p.app.shared))) / unsafe.Sizeof(*s))
	fd := p.newFile(memoryFile, mode, i)
	if int64(fd) < 0 {
		s.release()
		return fd
	}
	f := p.file(fd)
	f.size = copy(f.data[:], text[:n]) // for /proc/self/fd
	return fd
}

func (p *process) sealMemory(f *description, cmd uint64, seals uint32) uint64 {
	if f.kind != memoryFile {
		return invalid
	}
	s := &p.app.shared[f.id]
	if cmd == 1034 {
		return uint64(s.seals)
	}
	if seals&^31 != 0 {
		return invalid
	}
	if s.seals&sealSeal != 0 {
		return notPermitted
	}
	if seals&8 != 0 {
		for _, q := range processes {
			if q != nil && q.app == p.app && q.writes(s) {
				return busy
			}
		}
	}
	s.seals |= seals
	return 0
}

// writes says whether a mapping can change the object, now or after an
// mprotect.
func (m *fileMappings) writes(s *sharedMemory) bool {
	for i := range m.maps[:m.count] {
		if f := &m.maps[i]; f.shared == s && !f.readOnly {
			return true
		}
	}
	return false
}

// Shrinking keeps the pages, since other processes may still map them.
// Their contents are gone, also when the file grows again.
func (p *process) resizeMemory(f *description, size uint64) uint64 {
	s := &p.app.shared[f.id]
	switch {
	case size > maxMemoryFile:
		return ^uint64(26) // EFBIG
	case size < s.size && s.seals&sealShrink != 0, size > s.size && s.seals&sealGrow != 0:
		return notPermitted
	case size < s.size && s.root != 0:
		s.clearFrom(s.root, 39, 0, size)
	}
	s.size = size
	return 0
}

func (s *sharedMemory) clearFrom(addr uint64, shift int, base, from uint64) {
	if shift < 12 {
		clear(physicalMemory(addr, pageSize)[max(base, from)-base:])
		return
	}
	for i, child := range pageTable(uintptr(addr)) {
		if at := base + uint64(i)<<shift; child != 0 && at+1<<shift > from {
			s.clearFrom(child, shift-9, at, from)
		}
	}
}

func (p *process) memoryIO(f *description, addr, count, offset uint64, write, advance bool) uint64 {
	s := &p.app.shared[f.id]
	if write {
		if s.seals&sealWrite != 0 {
			return notPermitted
		}
		if f.flags&appendFile != 0 {
			offset = s.size
		}
		if offset >= maxMemoryFile {
			return ^uint64(26)
		}
		count = min(count, maxMemoryFile-offset)
		if s.seals&sealGrow != 0 {
			if offset >= s.size {
				return notPermitted
			}
			count = min(count, s.size-offset)
		}
	} else {
		count = min(count, s.size-min(offset, s.size))
	}
	access := uint64(vm.Write) // of the user's memory
	if write {
		access = vm.Read
	}
	count = min(count, transferMax)
	done := uint64(0)
	for done < count {
		at := offset + done
		n := min(count-done, pageSize-at&pageMask)
		user := p.user(addr+done, n, access)
		if user == nil {
			if done == 0 {
				return badAddress
			}
			break
		}
		if write {
			page := s.page(at, p.limit)
			if page == 0 {
				if done == 0 {
					return noMemory
				}
				break
			}
			copy(physicalMemory(uint64(page), pageSize)[at&pageMask:], user)
		} else if page := s.peek(at); page != 0 {
			copy(user, physicalMemory(uint64(page), pageSize)[at&pageMask:])
		} else {
			clear(user)
		}
		done += n
	}
	if write {
		s.size = max(s.size, offset+done)
	}
	if advance {
		f.pos = offset + done
	}
	return done
}

func (p *process) mapMemory(f *description, addr, size, prot, flags, offset uint64) uint64 {
	s := &p.app.shared[f.id]
	if f.flags&pathOnly != 0 {
		return badFD
	}
	if offset > maxMemoryFile || size > maxMemoryFile-offset {
		return noMemory
	}
	sealed := s.seals&sealWrite != 0
	if sealed && prot&vm.Write != 0 {
		return notPermitted
	}
	at := p.mapBacked(addr, size, prot, flags, fileMapping{base: offset, shared: s, readOnly: sealed})
	if int64(at) >= 0 {
		s.users++
	}
	return at
}

// A private mapping gets its own copy. A keymap arrives this way.
func (p *process) copyMemory(f *description, offset, size uint64) (*guestImage, []byte, uint64) {
	s := &p.app.shared[f.id]
	if offset >= s.size {
		return nil, nil, 0
	}
	size = min(size, s.size-offset)
	snap, data, err := p.newSnapshot(nil, size)
	if err != 0 {
		return nil, nil, err
	}
	snap.number = -1 // never found again
	for at := uint64(0); at < size; at += pageSize {
		out := data[at:min(at+pageSize, size)]
		if page := s.peek(offset + at); page != 0 {
			copy(out, physicalMemory(uint64(page), pageSize))
		} else {
			clear(out)
		}
	}
	return &snap.guestImage, data, 0
}
