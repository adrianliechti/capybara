//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// One GICv3 Interrupt Translation Service (ITS). A PCI requester ID and
// an MSI data word select an interrupt translation entry. That entry
// names a local peripheral interrupt (LPI) and a collection of interrupts
// routed to the same redistributor.
const (
	firstLPI   = 8192
	maxLPI     = 1 << 16
	itsValid   = 1 << 63
	itsAddress = 0x000ffffffffff000
	ittAddress = 0x000fffffffffff00
)

type vgicTranslator struct {
	created, initialized, enabled bool
	base, queue, reader, writer   uint64
	table                         [2]uint64 // GITS_BASER0 and 1, flat 8-byte entries
	head                          [maxCPUs]uint16
	pending                       [maxLPI]pendingLPI
}

// Keep only pending interrupts in the CPU interface's search path. All
// links are kernel-owned. Zero is outside the LPI INTID range.
type pendingLPI struct {
	next, prev     uint16
	target, config uint8
}

func (s *vgicTranslator) reset() {
	s.initialized, s.enabled = true, false
	s.reader, s.writer, s.queue = 0, 0, 0
	s.table[0] = 1<<56 | 7<<48
	s.table[1] = 4<<56 | 7<<48
	clear(s.head[:])
	clear(s.pending[:])
}

func (s *vgicTranslator) remove(n uint16) {
	p := &s.pending[n]
	if p.target == 0 {
		return
	}
	if p.prev == 0 {
		s.head[p.target-1] = p.next
	} else {
		s.pending[p.prev].next = p.next
	}
	if p.next != 0 {
		s.pending[p.next].prev = p.prev
	}
	*p = pendingLPI{}
}

func (k *kvmVM) pendLPI(n uint16, target int) {
	s := &k.devices.gic.its
	s.remove(n)
	if next := s.head[target]; next != 0 {
		s.pending[next].prev = n
	}
	s.pending[n] = pendingLPI{target: uint8(target + 1), next: s.head[target]}
	s.head[target] = n
	k.refreshLPI(n)
}

func (k *kvmVM) refreshLPI(n uint16) {
	g := &k.devices.gic
	p := &g.its.pending[n]
	if p.target != 0 {
		target := int(p.target - 1)
		prop := g.cpu[target].prop
		p.config = 0
		if uint64(n) < 2<<(prop&31) {
			addr := (prop & itsAddress) + uint64(n-firstLPI)
			if ptr := k.guest(addr, 1, vm.Read); ptr != nil {
				p.config = *(*byte)(ptr)
			}
		}
		if p.config&1 != 0 {
			k.wake(target)
		}
	}
}

func (k *kvmVM) refreshLPIs(target int) {
	s := &k.devices.gic.its
	for n := s.head[target]; n != 0; n = s.pending[n].next {
		k.refreshLPI(n)
	}
}

// All guest RAM pointers are short-lived and bounded to one page in
// one slot. Validate the address at each step of every table walk, even
// for values previously written by the ITS. The VMM can change them.
func (k *kvmVM) guest(addr, size, access uint64) unsafe.Pointer {
	a := k.lookup(addr)
	if a == nil || access == vm.Write && a.readonly || (addr&pageMask)+size > pageSize || size > a.size-(addr-a.ipa) {
		return nil
	}
	return unsafe.Pointer(k.owner.physical(a.va+(addr-a.ipa), access))
}

func (k *kvmVM) itsEntry(table, index, access uint64) *uint64 {
	if table&itsValid == 0 || index >= 1<<16 {
		return nil
	}
	page := uint64(4096) << (2 * min((table>>8)&3, 2))
	if index*8 >= page*((table&255)+1) {
		return nil
	}
	addr := (table & 0x0000ffffffffffff &^ (page - 1)) + index*8
	return (*uint64)(k.guest(addr, 8, access))
}

// Commands are consumed synchronously, so SYNC has no work to do.
// The device table holds a valid bit, ITT base and event ID width.
// A collection entry is a valid bit and a CPU ID. An ITT entry holds
// a valid bit, collection ID and physical INTID.
func (k *kvmVM) itsCommand(w0, w1, w2, w3 uint64) bool {
	g := &k.devices.gic
	s := &g.its
	op, dev := uint8(w0), w0>>32
	event, id := uint64(uint32(w1)), w1>>32
	coll, target := w2&65535, w2>>16&0xffffffff
	switch op {
	case 5: // SYNC
		return true
	case 8: // MAPD
		entry := k.itsEntry(s.table[0], dev, vm.Write)
		if entry == nil || w1&31 > 15 {
			return false
		}
		*entry = w2&(itsValid|ittAddress) | w1&31
		return true
	case 9: // MAPC
		entry := k.itsEntry(s.table[1], coll, vm.Write)
		if entry == nil || w2&itsValid != 0 && target >= uint64(g.cpus) {
			return false
		}
		*entry = w2&itsValid | target
		return true
	case 0x0d: // INVALL
		c := k.itsEntry(s.table[1], coll, vm.Read)
		if c != nil {
			if v := *c; v&itsValid != 0 && v&^itsValid < uint64(g.cpus) {
				k.refreshLPIs(int(v &^ itsValid))
			}
		}
		return true
	case 0x0e: // MOVALL
		dst := w3 >> 16 & 0xffffffff
		if target < uint64(g.cpus) && dst < uint64(g.cpus) && target != dst {
			for s.head[target] != 0 {
				k.pendLPI(s.head[target], int(dst))
			}
		}
		return true
	}

	d := k.itsEntry(s.table[0], dev, vm.Read)
	if d == nil {
		return false
	}
	device := *d
	if device&itsValid == 0 || event >= 2<<(device&15) {
		return false
	}
	itt := (*uint64)(k.guest((device&ittAddress)+event*8, 8, vm.Write))
	if itt == nil {
		return false
	}
	if op == 0xa || op == 0xb { // MAPTI, MAPI
		if op == 0xb {
			id = event
		}
		if id < firstLPI || id >= maxLPI {
			return false
		}
		*itt = itsValid | coll<<32 | id
		return true
	}
	entry := *itt
	id = uint64(uint32(entry))
	if entry&itsValid == 0 || id < firstLPI || id >= maxLPI {
		return false
	}
	n := uint16(id)
	switch op {
	case 0x0f: // DISCARD
		*itt = 0
		s.remove(n)
	case 4: // CLEAR
		s.remove(n)
	case 0x0c: // INV
		k.refreshLPI(n)
	case 1, 3: // MOVI, INT
		if op == 3 {
			coll = entry >> 32 & 65535
		}
		c := k.itsEntry(s.table[1], coll, vm.Read)
		if c == nil {
			return false
		}
		cpu := *c
		target = cpu &^ itsValid
		if cpu&itsValid == 0 || target >= uint64(g.cpus) {
			return false
		}
		if op == 1 {
			*itt = itsValid | coll<<32 | id
		}
		if op == 3 || s.pending[n].target != 0 {
			k.pendLPI(n, int(target))
		}
	default:
		return false
	}
	return true
}

func (k *kvmVM) itsCommands() {
	s := &k.devices.gic.its
	size := ((s.queue & 255) + 1) * 4096
	if !s.enabled || s.queue&itsValid == 0 || s.writer >= size || s.reader >= size || s.reader&1 != 0 {
		return
	}
	// Both offsets are 32-byte aligned and wrap within a single ring.
	for s.reader != s.writer {
		addr := (s.queue & itsAddress) + s.reader
		ptr := k.guest(addr, 32, vm.Read)
		if ptr == nil {
			s.reader |= 1 // stalled
			return
		}
		cmd := *(*[4]uint64)(ptr)
		k.itsCommand(cmd[0], cmd[1], cmd[2], cmd[3])
		s.reader = (s.reader + 32) % size
	}
}

func (k *kvmVM) itsMMIO(off uint64, size uint32, write bool, data *uint64) {
	s := &k.devices.gic.its
	switch {
	case off == 0:
		if write {
			s.enabled = *data&1 != 0
			k.itsCommands()
		} else {
			*data = 1 << 31 // Quiescent
			if s.enabled {
				*data |= 1
			}
		}
	case off == 4:
		*data = 0x43b
	case off&^7 == 8:
		// Physical LPIs, 8-byte entries, 16-bit IDs, processor numbers.
		typer := uint64(1 | 7<<4 | 15<<8 | 15<<13 | 15<<32 | 1<<36)
		gicRegister(&typer, off, size, write, data)
	case off&^7 == 0x80:
		if !write || !s.enabled {
			gicRegister(&s.queue, off, size, write, data)
			if write {
				s.reader = 0
			}
		}
	case off&^7 == 0x88:
		gicRegister(&s.writer, off, size, write, data)
		if write {
			if s.writer&1 != 0 {
				s.reader &^= 1
			}
			s.writer &= 0xfffe0
			k.itsCommands()
		}
	case off&^7 == 0x90 && !write:
		gicRegister(&s.reader, off, size, false, data)
	case off >= 0x100 && off < 0x110:
		if !write || !s.enabled {
			b := &s.table[(off-0x100)/8]
			const fixed = 7<<56 | 31<<48 | 1<<62 // type, entry size, flat tables
			old := *b
			gicRegister(b, off, size, write, data)
			*b = *b&^fixed | old&fixed
		}
	case off == 0xffe8:
		*data = 0x30
	}
}
