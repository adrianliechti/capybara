//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	kvmMaxCPUs         = maxCPUs
	kvmRunBytes        = pageSize
	kvmIRQLine         = 0x4008ae61
	kvmIRQFD           = 0x4020ae76
	kvmIOEventFD       = 0x4040ae79
	kvmGetMPState      = 0x8004ae98
	kvmSetMPState      = 0x4004ae99
	kvmSignalMSI       = 0x4020aea5
	kvmGetOneReg       = 0x4010aeab
	kvmSetOneReg       = 0x4010aeac
	kvmVCPUInit        = 0x4020aeae
	kvmPreferredTarget = 0x8020aeaf
	kvmGetRegList      = 0xc008aeb0
	kvmCreateDevice    = 0xc00caee0
	kvmSetDeviceAttr   = 0x4018aee1
	kvmGetDeviceAttr   = 0x4018aee2
	kvmHasDeviceAttr   = 0x4018aee3
	kvmGenericV8       = 5
	kvmPowerOff        = 1
	kvmPSCI            = 4
	kvmPMU             = 8
	kvmStopped         = 5
)

type kvmArchCPU struct {
	pmu             virtualPMU
	features        uint32
	pending         uint32 // saved ESR for a userspace MMIO completion
	lines, reported uint64
	spsr            [4]uint64
}

func kvmArchExtension(cap uint64) uint64 {
	switch cap {
	case 14, 70, 102: // MP_STATE, ONE_REG, ARM_PSCI_0_2
		return 1
	case 126: // ARM_PMU_V3
		return 1
	case 165: // ARM_VM_IPA_SIZE
		return maxIPA
	}
	return kvmDeviceExtension(cap)
}

func (p *process) kvmSystemIoctl(op uint32, arg uint64) uint64 { return kvmNotTTY }

func (k *kvmVM) checkCPU(id int) uint64 {
	// CTRL_INIT fixes the size and layout of the redistributors.
	if k.devices.gic.initialized {
		return busy
	}
	return 0
}

func (v *kvmCPU) initRun(s *sharedMemory, limit uint64) bool { return true }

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
		k.wake(id)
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
