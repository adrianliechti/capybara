//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

// Linux KVM UAPI. Match the full ioctl including direction and
// structure size. KVM_CHECK_EXTENSION works on both system and VM fds.
// Unsupported capabilities return 0, unknown ioctls ENOTTY.
const (
	kvmGetAPIVersion       = 0xae00
	kvmCreateVM            = 0xae01
	kvmCheckExtension      = 0xae03
	kvmGetVCPUMmapSize     = 0xae04
	kvmCreateVCPU          = 0xae41
	kvmSetUserMemoryRegion = 0x4020ae46
	kvmRunCPU              = 0xae80
	kvmNotTTY              = ^uint64(24)
)

const (
	exitMMIO          = 6
	exitIntr          = 10
	exitInternalError = 17
	exitSystemEvent   = 24
)

// The VMM may modify this entire page while a vCPU runs. It supplies
// immediate_exit and the data for a read. Keep all control state separate.
type kvmRun struct {
	window, immediate uint8
	_                 [6]byte
	reason            uint32
	ready, iflag      uint8
	flags             uint16
	cr8, apicBase     uint64
	addr, data        uint64
	length            uint32
	write             uint8
	_                 [251]byte
	level             uint64
}

var _ [32]byte = [unsafe.Offsetof(kvmRun{}.addr)]byte{}
var _ [304]byte = [unsafe.Offsetof(kvmRun{}.level)]byte{}

type kvmCPU struct {
	kvmArchCPU
	sleeper                 *thread
	shared                  *sharedMemory
	run                     *kvmRun
	running                 uint32
	ready, stopped, waiting bool
}

func kvmExtension(cap uint64) uint64 {
	switch cap {
	case 3, 21, 30, 81: // USER_MEMORY, DESTROY_MEMORY_REGION_WORKS, JOIN_MEMORY_REGIONS_WORKS, READONLY_MEM
		return 1
	case 9, 66, 128: // NR_VCPUS, MAX_VCPUS, MAX_VCPU_ID
		return kvmMaxCPUs
	case 10: // NR_MEMSLOTS
		return kvmSlots
	case 40, 105, 136: // INTERNAL_ERROR_DATA, CHECK_EXTENSION_VM, IMMEDIATE_EXIT
		return 1
	}
	return kvmArchExtension(cap)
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
			return kvmRunBytes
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
		return p.kvmSystemIoctl(op, arg)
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
		if arg >= kvmMaxCPUs {
			return invalid
		}
		v := &k.cpu[arg]
		if v.shared != nil {
			return exists
		}
		if code := k.checkCPU(int(arg)); code != 0 {
			return code
		}
		s := p.newShared(kvmRunBytes)
		if s == nil {
			return noMemory
		}
		addr := s.page(0, p.limit)
		if addr == 0 || !v.initRun(s, p.limit) {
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
	if size != kvmRunBytes || offset != 0 || flags&3 != 1 || prot&vm.Exec != 0 {
		return invalid
	}
	s := p.hyp.machines[f.id].cpu[f.size].shared
	at := p.mapBacked(addr, size, prot, flags, fileMapping{shared: s})
	if int64(at) >= 0 {
		s.users++
	}
	return at
}
