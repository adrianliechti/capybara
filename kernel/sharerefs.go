//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
)

// The foreign filesystem drivers operate on paths. Remember an issued
// handle across local and remote renames. Allocate the index lazily and
// grow in blocks so a directory listing need not fit in one block.
const (
	refBlocks    = 32
	refsPerBlock = 2048
	refLimit     = refBlocks * refsPerBlock
)

type shareRef struct {
	hostRef
	id, next uint32
}

type shareRefs struct {
	frame uint64
	items [refsPerBlock]shareRef
	heads [16384]uint32 // use the first block's spare space as the index
}

var _ [blockSize - unsafe.Sizeof(shareRefs{})]byte

func (s *fileShare) release() {
	for _, b := range s.refs {
		if b != nil {
			frames.ReleaseBlock(b.frame)
		}
	}
	freeKernelPages(unsafe.Pointer(s), 1)
}

func (s *fileShare) ref(i uint32) *shareRef {
	return &s.refs[i/refsPerBlock].items[i%refsPerBlock]
}

// Bucket and free list links are one-based. A released slot receives a
// new generation before reuse. Never wrap a generation onto a live ID.
func (s *fileShare) remember(m *external, path []byte) uint32 {
	hash := m.PathHash(path) % uint32(len(s.refs[0].heads))
	if s.used != 0 {
		for link := s.refs[0].heads[hash]; link != 0; {
			r := s.ref(link - 1)
			if mediaPrefix(m, path, r.data[:r.n]) == len(path) {
				return r.id
			}
			link = r.next
		}
	}
	var r *shareRef
	i := s.used
	if s.free != 0 {
		i = s.free - 1
		r = s.ref(i)
		s.free = r.next
		r.id += refLimit
	} else {
		if i == refLimit {
			return 0
		}
		if i%refsPerBlock == 0 {
			frame := frames.Block()
			if frame == 0 {
				return 0
			}
			b := physicalMemory(frame, blockSize)
			clear(b)
			block := (*shareRefs)(unsafe.Pointer(&b[0]))
			block.frame = frame
			s.refs[i/refsPerBlock] = block
		}
		s.used++
		r = s.ref(i)
		r.id = i + 2
	}
	r.n, r.instance = copy(r.data[:], path), uint64(m.instance)
	head := &s.refs[0].heads[hash]
	r.next, *head = *head, i+1
	return r.id
}

func (s *fileShare) moved(m *external, from, to []byte) {
	if s.root.disk != nil || s.root.instance != uint64(m.instance) {
		return
	}
	s.root.moved(m, from, to)
	if s.used == 0 {
		return
	}
	heads := s.refs[0].heads[:]
	clear(heads)
	for i := range s.used {
		r := s.ref(i)
		if r.n == 0 {
			continue
		}
		r.moved(m, from, to)
		if r.n == 0 {
			if r.id <= fs.ShareMask-refLimit {
				r.next, s.free = s.free, i+1
			}
			continue
		}
		head := &heads[m.PathHash(r.data[:r.n])%uint32(len(heads))]
		r.next, *head = *head, i+1
	}
}
