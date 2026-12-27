//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux ARM64 KVM UAPI. Match the full ioctl including direction and
// structure size. KVM_CHECK_EXTENSION works on both system and VM fds.
// Unsupported capabilities return 0, unknown ioctls ENOTTY.
const (
	kvmGetAPIVersion       = 0xae00
	kvmCreateVM            = 0xae01
	kvmCheckExtension      = 0xae03
	kvmGetVCPUMmapSize     = 0xae04
	kvmCreateVCPU          = 0xae41
	kvmSetUserMemoryRegion = 0x4020ae46
	kvmIRQLine             = 0x4008ae61
	kvmIRQFD               = 0x4020ae76
	kvmIOEventFD           = 0x4040ae79
	kvmRunCPU              = 0xae80
	kvmGetMPState          = 0x8004ae98
	kvmSetMPState          = 0x4004ae99
	kvmSignalMSI           = 0x4020aea5
	kvmGetOneReg           = 0x4010aeab
	kvmSetOneReg           = 0x4010aeac
	kvmVCPUInit            = 0x4020aeae
	kvmPreferredTarget     = 0x8020aeaf
	kvmGetRegList          = 0xc008aeb0
	kvmCreateDevice        = 0xc00caee0
	kvmSetDeviceAttr       = 0x4018aee1
	kvmGetDeviceAttr       = 0x4018aee2
	kvmHasDeviceAttr       = 0x4018aee3
	kvmNotTTY              = ^uint64(24)
	kvmGenericV8           = 5
	kvmPowerOff            = 1
	kvmPSCI                = 4
	kvmPMU                 = 8
	kvmStopped             = 5
)

// The VMM may modify this entire page while a vCPU runs. It supplies
// immediate_exit and the data for a read. Keep all control state separate.
type kvmRun struct {
	window, immediate uint8
	_                 [6]byte
	reason            uint32
	_                 [20]byte
	addr, data        uint64
	length            uint32
	write             uint8
	_                 [251]byte
	level             uint64
}

var _ [32]byte = [unsafe.Offsetof(kvmRun{}.addr)]byte{}
var _ [304]byte = [unsafe.Offsetof(kvmRun{}.level)]byte{}

type kvmCPU struct {
	pmu                     virtualPMU
	sleeper                 *thread
	shared                  *sharedMemory
	run                     *kvmRun
	running                 uint32
	ready, stopped, waiting bool
	features                uint32
	pending                 uint32 // saved ESR for a userspace MMIO completion
	lines, reported         uint64
	spsr                    [4]uint64
}

func kvmExtension(cap uint64) uint64 {
	switch cap {
	case 3, 21, 30, 81: // USER_MEMORY, DESTROY_MEMORY_REGION_WORKS, JOIN_MEMORY_REGIONS_WORKS, READONLY_MEM
		return 1
	case 9, 66, 128: // NR_VCPUS, MAX_VCPUS, MAX_VCPU_ID
		return maxCPUs
	case 10: // NR_MEMSLOTS
		return kvmSlots
	case 14, 40, 70, 102, 105, 136: // MP_STATE, INTERNAL_ERROR_DATA, ONE_REG, ARM_PSCI_0_2, CHECK_EXTENSION_VM, IMMEDIATE_EXIT
		return 1
	case 126: // ARM_PMU_V3
		return 1
	case 165: // ARM_VM_IPA_SIZE
		return maxIPA
	}
	return kvmDeviceExtension(cap)
}

func (p *process) kvmFD(k *kvmVM, kind, index int) uint64 {
	fd := p.newFile(kind, 2|closeOnExec, k.index)
	if f := p.file(fd); f != nil {
		f.size = index
		k.refs++
	}
	return fd
}

func (p *process) dropKVM(f *description) {
	// Exit releases all machines before tearing down the fd table.
	if k := p.hyp.machines[f.id]; k != nil {
		k.refs--
		if k.refs == 0 {
			k.destroy(&p.memory)
		}
	}
}

func (p *process) kvmIoctl(t *thread, f *description, op uint32, arg uint64) uint64 {
	if op == kvmCheckExtension && (f.kind == kvmFile || f.kind == kvmVMFile) {
		return kvmExtension(arg)
	}
	if f.kind == kvmFile {
		switch op {
		case kvmGetAPIVersion:
			return 12
		case kvmGetVCPUMmapSize:
			return pageSize
		case kvmCreateVM:
			k, err := p.newVM(arg)
			if err != 0 {
				return err
			}
			fd := p.kvmFD(k, kvmVMFile, 0)
			if int64(fd) < 0 {
				k.destroy(&p.memory)
			}
			return fd
		}
		return kvmNotTTY
	}
	k := p.hyp.machines[f.id]
	if k == nil {
		return badFD
	}
	if f.kind == kvmCPUFile {
		return p.cpuIoctl(t, k, f.size, op, arg)
	}
	if f.kind == kvmDeviceFile {
		return p.deviceAttr(k, f.size, op, arg)
	}
	switch op {
	case kvmCreateVCPU:
		if arg >= maxCPUs {
			return invalid
		}
		v := &k.cpu[arg]
		if v.shared != nil {
			return exists
		}
		if k.devices.gic.initialized {
			// CTRL_INIT fixes the size and layout of the redistributors.
			return busy
		}
		s := p.newShared(pageSize)
		if s == nil {
			return noMemory
		}
		addr := s.page(0, p.limit)
		if addr == 0 {
			s.release()
			return noMemory
		}
		fd := p.kvmFD(k, kvmCPUFile, int(arg))
		if int64(fd) < 0 {
			s.release()
			return fd
		}
		v.shared, v.run = s, (*kvmRun)(unsafe.Pointer(direct(addr)))
		return fd
	case kvmPreferredTarget:
		b := p.words(arg, 4, vm.Write)
		if b == nil {
			return badAddress
		}
		clear(b)
		b[0] = kvmGenericV8
		return 0
	case kvmSetUserMemoryRegion:
		b := p.words(arg, 4, vm.Read)
		if b == nil {
			return badAddress
		}
		slot, a := b[0], hypRegion{ipa: b[1], size: b[2], va: b[3]}
		if slot>>32&^2 != 0 {
			return invalid
		}
		a.readonly = slot>>32 == 2
		return p.setSlot(k, uint64(uint32(slot)), a)
	}
	return p.deviceIoctl(k, op, arg)
}

func (p *process) mapKVM(f *description, addr, size, prot, flags, offset uint64) uint64 {
	if !p.canKVM() || f.flags&pathOnly != 0 {
		return badFD
	}
	if size != pageSize || offset != 0 || flags&3 != 1 || prot&vm.Exec != 0 {
		return invalid
	}
	s := p.hyp.machines[f.id].cpu[f.size].shared
	at := p.mapBacked(addr, size, prot, flags, fileMapping{shared: s})
	if int64(at) >= 0 {
		s.users++
	}
	return at
}

func (p *process) cpuIoctl(t *thread, k *kvmVM, id int, op uint32, arg uint64) uint64 {
	v := &k.cpu[id]
	if v.running != 0 {
		return busy
	}
	if op == kvmVCPUInit {
		init := p.words(arg, 4, vm.Read)
		if init == nil {
			return badAddress
		}
		first := init[0]
		features := uint32(first >> 32)
		if uint32(first) != kvmGenericV8 || features&^(kvmPowerOff|kvmPSCI|kvmPMU) != 0 ||
			init[1]|init[2]|init[3] != 0 || v.ready && features != v.features {
			return invalid
		}
		v.features, v.stopped = features, features&kvmPowerOff != 0
		v.pending, v.waiting, v.lines, v.reported = 0, false, 0, 0
		v.spsr = [4]uint64{}
		v.pmu = virtualPMU{initialized: v.pmu.initialized, irq: v.pmu.irq}
		k.reset(id)
		return 0
	}
	if !v.ready {
		return ^uint64(7) // ENOEXEC
	}
	switch op {
	case kvmGetDeviceAttr, kvmSetDeviceAttr, kvmHasDeviceAttr:
		return p.pmuAttr(v, op, arg)
	case kvmGetOneReg, kvmSetOneReg, kvmGetRegList:
		return p.kvmRegister(k, id, op, arg)
	case kvmGetMPState:
		state := uint64(0)
		if v.stopped {
			state = kvmStopped
		}
		if !p.putInt(arg, state) {
			return badAddress
		}
		return 0
	case kvmSetMPState:
		buf := p.user(arg, 4, vm.Read)
		if buf == nil {
			return badAddress
		}
		state := *(*uint32)(unsafe.Pointer(&buf[0]))
		if state != 0 && state != kvmStopped {
			return invalid
		}
		v.stopped, v.waiting = state == kvmStopped, false
		return 0
	case kvmRunCPU:
		if arg != 0 {
			return invalid
		}
		if k.changing {
			return interrupted
		}
		v.sleeper = nil
		v.running = thisCPU().index + 1
		err := p.kvmRun(t, k, id)
		v.running = 0
		if !k.devices.gic.initialized {
			// KVM_CAP_ARM_USER_IRQ reports levels on every exit, even
			// MMIO and EINTR. Never trust the VMM's copy on re-entry.
			v.reported, _ = v.deviceIRQs(k.frame(id), counter())
			v.run.level = v.reported
		}
		return err
	}
	return kvmNotTTY
}
