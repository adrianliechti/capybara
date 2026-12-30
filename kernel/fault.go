//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

// Each CPU can reserve a few physical frames while the mapping layout is
// stable. Only the CPU that owns this batch can install its pages. A writer
// returns every unused frame before it can observe the family's usage,
// change the mapping, or switch this CPU's process.
type faultBatch struct {
	next uintptr
	n    int
}

// Only fault handlers holding shared access can contend here. All other
// allocator users have already waited for those handlers in lock.
var faultTurn struct{ next, serving uint32 }

func (b *faultBatch) refill(m *memory) {
	acquire(&faultTurn)
	if charged := m.account.charged; charged < m.limit {
		limit := min(32, int((m.limit-charged)/pageSize))
		at, n := frames.PageBatch(limit)
		b.next, b.n = uintptr(at), n
		m.used += uint64(n) * pageSize
		m.account.charged += uint64(n) * pageSize
	}
	releaseLock(&faultTurn)
}

func (b *faultBatch) drop(m *memory) {
	for b.n > 0 {
		b.n--
		m.freePage(b.next + uintptr(b.n)*pageSize)
	}
}

//go:noescape
func loadLeaf(entry *uint64) uint64

// publishEmpty installs a cleared page only if no other CPU won the fault.
//
//go:noescape
func publishEmpty(entry *uint64, value uint64) bool

// Under shared access the only allowed transition is from a missing
// 4 KiB page to its final mapping in an existing leaf table. Leave table
// allocation, huge pages, executable code, file and shared mappings,
// protection changes and copy-on-write to the ordinary fault handler.
func (p *process) parallelFault(c *processor, va, access uint64) bool {
	if va < vm.Base || va >= vm.Limit || access != vm.Write && access != vm.Read || p.exited || p.execing || p.stopped {
		return false
	}
	prot := p.space.Protection(va)
	if prot&access == 0 || prot&vm.Exec != 0 || p.mapping(va) != nil {
		return false
	}
	e, _ := p.leaf(va, false)
	if e == nil || loadLeaf(e) != 0 {
		return false
	}
	b := &c.batch
	if b.n == 0 {
		b.refill(&p.memory)
		if b.n == 0 {
			return false
		}
	}
	// Clearing happens outside the allocator lock. On a collision the
	// frame remains in this batch and ordinary dispatch rechecks the PTE.
	zeroPage(direct(b.next))
	if !publishEmpty(e, uint64(b.next)|permissions(prot)) {
		return false
	}
	b.n--
	b.next += pageSize
	publishPage()
	return true
}
