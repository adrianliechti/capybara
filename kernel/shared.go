//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

// MAP_SHARED | MAP_ANONYMOUS shares a sparse set of pages across a fork.
// A separate tree lets either process fault in the first copy of a page,
// even after the other has split its mapping or thrown away a translation.
// The family pays for the tree and pages once. Entries are plain physical
// addresses, never translation descriptors.
type sharedMemory struct {
	account *application
	users   int
	root    uint64
	key     uint64 // range of futex keys above all user addresses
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
	if s.users--; s.users == 0 && s.root != 0 {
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
