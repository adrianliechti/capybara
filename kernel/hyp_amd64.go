//go:build baremetal

package main

// The guest CPU interface is currently ARM64 only.
type hypervisor uint8

func (*hypervisor) irqEvent(*description) bool                         { return false }
func (*hypervisor) active() bool                                       { return false }
func (*hypervisor) pinned(start, end uint64) bool                      { return false }
func (*hypervisor) release(m *memory)                                  {}
func (*process) canKVM() bool                                          { return false }
func (*process) dropKVM(*description)                                  {}
func (*process) kvmIoctl(*thread, *description, uint32, uint64) uint64 { return unsupported }
func (*process) mapKVM(*description, uint64, uint64, uint64, uint64, uint64) uint64 {
	return unsupported
}
