//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/vm"

// Keep the break away from the first-fit mmap area and the ELF, which
// are separated by the kernel's low mappings. brk reports the old break
// (not -errno) if a request cannot be satisfied.
const breakBase = 1 << 46

func (p *process) sysinfo(addr uint64) uint64 {
	// Both Linux ABIs use a 112-byte struct with a final 32-bit mem_unit.
	info := p.words(addr, 14, vm.Write)
	if info == nil {
		return badAddress
	}
	clear(info)
	info[0] = system.nanoseconds(counter())/1e9 - startedAt
	info[4], info[5], info[13] = frames.Total(), frames.Free(), 1
	for _, q := range processes {
		if q != nil {
			for i := range q.threads[:q.threadEnd] {
				if q.threads[i].status != unused {
					info[10]++
				}
			}
		}
	}
	return 0
}

// All threads use the normal scheduling policy and priority zero. A thread
// ID outside the calling application is invisible, as with tgkill.
func (p *process) scheduling(call, id, arg, addr uint64) uint64 {
	if int32(id) < 0 || call == 121 && arg == 0 {
		return invalid
	}
	if call == 123 && (uint32(arg) < 8 || arg%8 != 0) {
		return invalid
	}
	target := p
	if id != 0 && id != p.pid {
		target = nil
		for _, q := range processes {
			if q != nil && !q.exited && q.app == p.app {
				for i := range q.threads[:q.threadEnd] {
					if t := &q.threads[i]; t.tid == id && t.status != unused {
						target = q
					}
				}
			}
		}
		if target == nil {
			return noProcess
		}
	}
	switch call {
	case 120:
		return 0 // SCHED_OTHER
	case 121:
		if !p.putInt(arg, 0) { // struct sched_param.sched_priority
			return badAddress
		}
		return 0
	}
	dst := p.words(addr, 1, vm.Write)
	if dst == nil {
		return badAddress
	}
	dst[0] = 1<<uint(target.cpuTotal()&63) - 1
	return 8
}

func (m *memory) brk(addr uint64) uint64 {
	old := m.programBreak
	if addr < breakBase || addr >= vm.Limit {
		return old
	}
	start, end := vm.Length(old), vm.Length(addr)
	if end == 0 {
		return old
	}
	if end > start {
		if m.space.Gap(start, end-start) != start || !m.space.Set(start, end-start, vm.Read|vm.Write, false) {
			return old
		}
	} else if end < start {
		if m.hyp.pinned(end, start) || !m.canRemove(end, start) || !m.space.Set(end, start-end, 0, true) || !m.change(end, start-end, 0, true) {
			return old
		}
		m.forget(end, start)
	}
	m.programBreak = addr
	return addr
}

// mincore must observe residency without faulting the queried pages in.
func (p *process) mincore(addr, length, vec uint64) uint64 {
	if addr&pageMask != 0 {
		return invalid
	}
	if addr >= vm.Limit || length > vm.Limit-addr {
		return noMemory
	}
	if length == 0 {
		return 0
	}
	count := (length + pageMask) / pageSize
	for i := uint64(0); i < count; i++ {
		at := addr + i*pageSize
		if at < vm.Base {
			if prot, _ := p.exe.Lookup(at); prot == 0 {
				return noMemory
			}
		} else if !p.space.Covers(at, pageSize) {
			return noMemory
		}
		out := p.user(vec+i, 1, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0] = 0
		if entry, _ := p.leaf(at, false); entry != nil && loadLeaf(entry)&userAccess != 0 {
			out[0] = 1
		}
	}
	return 0
}

func (p *process) uname(addr uint64) uint64 {
	b := p.user(addr, 65*6, vm.Write)
	if b == nil {
		return badAddress
	}
	clear(b)
	copy(b, "Capybara")
	copy(b[65:129], hostName())
	copy(b[130:194], version)
	copy(b[195:], "Capybara")
	if elfMachine == vm.MachineARM64 {
		copy(b[260:], "aarch64")
	} else {
		copy(b[260:], "x86_64")
	}
	copy(b[325:], "(none)")
	return 0
}

func (p *process) prlimit(pid, resource, set, get uint64) uint64 {
	q := p
	if pid != 0 && pid != p.pid {
		q = byPID(pid)
		if q == nil || q.app != p.app {
			return noProcess
		}
	}
	var soft, hard uint64
	switch resource {
	case 3: // RLIMIT_STACK
		soft, hard = 8<<20, 8<<20
	case 4: // no core files
	case 7: // RLIMIT_NOFILE
		soft, hard = q.softFiles, q.hardFiles
	default:
		return invalid
	}
	var next, maxFiles uint64
	if set != 0 {
		in := p.words(set, 2, vm.Read)
		if in == nil {
			return badAddress
		}
		next, maxFiles = in[0], in[1]
		if next > maxFiles {
			return invalid
		}
		if maxFiles > hard || resource != 7 && (next != soft || maxFiles != hard) {
			return notPermitted
		}
	}
	if get != 0 {
		out := p.words(get, 2, vm.Write)
		if out == nil {
			return badAddress
		}
		out[0], out[1] = soft, hard
	}
	if set != 0 && resource == 7 {
		q.softFiles, q.hardFiles = next, maxFiles
	}
	return 0
}

func (p *process) rusage(t *thread, who, addr uint64) uint64 {
	ticks := p.ran
	switch int32(who) {
	case 0:
	case 1:
		ticks = t.elapsed
	case -1:
		ticks = p.childTicks
	default:
		return invalid
	}
	out := p.words(addr, 18, vm.Write)
	if out == nil {
		return badAddress
	}
	clear(out)
	out[0], out[1] = ticks/p.hz, ticks%p.hz*1e6/p.hz
	return 0
}
