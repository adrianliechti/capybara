//go:build capybara_mmu && (arm64 || amd64) && linux

// Built into Roomette using -overlay. This is the only code that knows
// both Capybara's private syscall and the Linux kw_cpu event record.
package roomette

import (
	"encoding/binary"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/adrianliechti/roomette/internal/a64"
)

const (
	capybaraGuest = 0x4342
	capybaraAMD64 = runtime.GOARCH == "amd64"
)

type capybaraMMU struct {
	enabled, translated bool
	generation          uintptr
}

func capybaraAvailable() bool {
	version, _, err := syscall.RawSyscall(capybaraGuest, 0, 0, 0)
	return err == 0 && version == 0x43420001
}

func (s *capybaraMMU) flush(base, pgd, start, end uint64) {
	_, _, err := syscall.RawSyscall6(capybaraGuest, 2, uintptr(base), uintptr(pgd), uintptr(start), uintptr(end), 0)
	if err != 0 {
		s.generation++ // fall back to rebuilding on the next entry
	}
}

func (n *native) interpretLocal(cpu, regs, limit uint64) uint64 {
	if capybaraAMD64 {
		return uint64(n.x86.Interpret(cpu, regs, limit, nil, nil))
	}
	return uint64(n.ref.Run(cpu, regs, limit))
}

func (n *native) runCapybara(cpu, regs uint64) uint64 {
	if n.shadow.translated {
		// Direct stores bypass the other architecture's code-page
		// watchers. Discard its cached code before allowing such stores.
		if capybaraAMD64 {
			if n.fast != nil {
				n.fast.Reset()
			}
		} else {
			n.x86.Close()
			n.x86.EnableNative()
		}
		n.shadow.translated = false
		n.shadow.generation++
	}
	c := n.ram[cpu:][:64]
	le := binary.LittleEndian
	irq := n.irqWord(cpu)
	for {
		if n.pending(irq) {
			return n.interrupted(cpu)
		}
		budget := le.Uint64(c[a64.CPUBudget:])
		if (!capybaraAMD64 && !n.fullISA) || budget <= 1 {
			return n.interpretLocal(cpu, regs, budget)
		}
		n.ref.ClearReservation()
		event, far, err := syscall.RawSyscall6(capybaraGuest, 1,
			uintptr(unsafe.Pointer(&n.ram[0])), uintptr(len(n.ram)),
			uintptr(cpu), uintptr(regs), n.shadow.generation)
		runtime.KeepAlive(n.ram)
		if err != 0 {
			return n.interpretLocal(cpu, regs, budget)
		}
		// Native execution uses timer slices. Only the syscall retires at
		// an exactly known boundary. A tick ends the remaining slice.
		cost := budget
		switch event {
		case a64.EvSyscall:
			cost = 1
		case a64.EvBudget:
		case 2, 3, 4: // read, write, instruction abort
			// Recheck with Roomette. A real page fault must reach Linux
			// without retrying a store-exclusive after the exception
			// cleared the monitor. Otherwise a COW page can livelock.
			access := uint32(event - 2)
			n.ref.SetAddressSpace(n.addressSpace(cpu))
			if n.ref.Space().UserPage(uint64(far), access) != nil {
				// A valid page may overlap Capybara's privileged mappings.
				return n.interpretLocal(cpu, regs, budget)
			}
			clear(c[a64.CPUEvent:])
			le.PutUint32(c[a64.CPUEvent:], 2) // KW_EV_FAULT
			le.PutUint32(c[a64.CPUEvent+4:], access)
			le.PutUint64(c[a64.CPUEvent+8:], uint64(far))
			return 2
		default:
			// Roomette owns system registers, instructions
			// unavailable on this CPU, and the precise single-step path.
			if ev := n.interpretLocal(cpu, regs, 1); ev != 0 || le.Uint64(c[a64.CPUBudget:]) == 0 {
				return ev
			}
			continue
		}
		le.PutUint64(c[a64.CPUBudget:], budget-cost)
		le.PutUint64(c[a64.CPUICount:], le.Uint64(c[a64.CPUICount:])+cost)
		clear(c[a64.CPUEvent:])
		le.PutUint32(c[a64.CPUEvent:], uint32(event))
		return uint64(event)
	}
}
