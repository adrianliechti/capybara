//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// The VM owns a root, three I/O bitmap pages, two MSR bitmap pages,
// and a control page and host save area per vCPU. All physical addresses
// come from Capybara. None of this state is accessible in the VMM.
const (
	hypState   = (6 + 2*kvmMaxCPUs) * pageSize
	svmBackend = 1
	vmxBackend = 2
)

type x86Virtualization struct {
	vmx       vmxCapabilities
	backend   uint8
	flushASID bool
	// Invalidate old ASIDs when switching machines or replacing memory.
	active     uintptr
	generation uint64
}

type kvmArch struct {
	backend    uint8
	generation uint64
}

// Page aligned host save/VMXON pages in the identity-mapped kernel.
var x86HostPages [(maxCPUs + 1) * pageSize]byte
var x86Generation uint64

func x86CPUID(leaf, subleaf uint32) (a, b, c, d uint32)

func initX86KVM(c *processor) {
	host := (uintptr(unsafe.Pointer(&x86HostPages[0]))+pageMask)&^pageMask + uintptr(c.index)*pageSize
	_, b, ecx, d := x86CPUID(0, 0)
	if b == 0x68747541 && d == 0x69746e65 && ecx == 0x444d4163 { // AuthenticAMD
		if enableSVM(host, &c.virt) {
			c.virt.backend = svmBackend
		}
	} else if b == 0x756e6547 && d == 0x49656e69 && ecx == 0x6c65746e { // GenuineIntel
		if enableVMX(host, &c.virt.vmx) {
			c.virt.backend = vmxBackend
		}
	}
}

// An ASID belongs to one vCPU on one physical processor. A CPU switch
// requires a flush even when returning to a previous CPU because the
// guest may have invalidated translations on the intervening one.
func (v *kvmCPU) switched(k *kvmVM, c *processor) bool {
	if c.virt.active == v.area && c.virt.generation == k.generation && v.lastCPU == c.index+1 {
		return false
	}
	v.lastCPU = c.index + 1
	c.virt.active, c.virt.generation = v.area, k.generation
	return true
}

func kvmAvailable() bool { return thisCPU().virt.backend != 0 }
func kvmAddressBits(kind uint64) uint64 {
	if kind != 0 {
		return 0
	}
	return 40
}

func (k *kvmVM) initArch(bits uint64) {
	k.backend = thisCPU().virt.backend
	// Intercept every port and every MSR before the guest can use one.
	bitmap := bytesOf(direct(k.base+pageSize), 5*pageSize)
	for i := range bitmap {
		bitmap[i] = 0xff
	}
	k.nextGeneration()
}

func (k *kvmVM) nextGeneration() {
	x86Generation++
	k.generation = x86Generation
}

func (k *kvmVM) clearMappings(m *memory) {
	// Any CPU that used this root must flush before its next entry.
	k.nextGeneration()
	freeNested(m, k.base, 39)
}

func freeNested(m *memory, addr uintptr, shift uint) {
	for i, entry := range pageTable(addr) {
		if entry&1 == 0 {
			continue
		}
		if entry&largePage == 0 {
			sub := uintptr(entry & physMask)
			if shift > 21 {
				freeNested(m, sub, shift-9)
			}
			m.freePage(sub)
		}
		pageTable(addr)[i] = 0
	}
}

// A nested translation may span 2 MiB only when the entire guest range
// and VMM block have the same offset, ownership and permissions.
func (p *process) mapNested(k *kvmVM, addr uint64, write bool) (bool, uint64) {
	slot := k.lookup(addr)
	if slot == nil || slot.readonly && write {
		return false, 0
	}
	access := uint64(vm.Write)
	bits := uint64(present | writePage | userAccess)
	if k.backend == vmxBackend {
		bits |= 6 << 3 // EPT R/W/X, write-back memory
	}
	if slot.readonly {
		access = vm.Read
		bits &^= writePage
	}
	va := slot.va + addr - slot.ipa
	pa := p.privatePhysical(va, access)
	if pa == 0 {
		return false, noMemory
	}
	host, _ := p.leaf(va, false)
	if *host&borrowedPages != 0 {
		return false, invalid
	}
	table := pageTable(k.base)
	for shift := uint(39); ; shift -= 9 {
		e := &table[addr>>shift&511]
		if *e == 0 {
			if shift == 12 {
				publish(e, uint64(pa-directMap)&physMask|bits)
				return true, 0
			}
			if start := addr &^ blockMask; shift == 21 && isBlock(*host) && (addr^va)&blockMask == 0 &&
				start >= slot.ipa && start+blockSize <= slot.ipa+slot.size {
				publish(e, *host&physMask|bits|largePage)
				return true, 0
			}
			next := p.allocate()
			if next == 0 {
				return false, noMemory
			}
			publish(e, uint64(next)|tableDesc)
		} else if shift == 12 || *e&largePage != 0 {
			// A protection fault on a present leaf cannot be fixed by
			// retrying the same translation.
			return false, 0
		}
		table = pageTable(uintptr(*e & physMask))
	}
}
