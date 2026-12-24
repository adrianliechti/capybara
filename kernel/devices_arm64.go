//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

// Only QEMU's virt machine so far. The Raspberry Pi has a kernel of its own.
func initStorage() (block.Device, string) { return &virtioBlock, virtioBlock.init() }
func initLink() string                    { return nic.init() }
func startRandom()                        { rng.init(4, 0) }
func randomBytes(b []byte) bool           { return rng.read(b) }
func diskName() string                    { return "VirtIO block" }
func nicName() string                     { return "VirtIO network" }
func wantedCPUs() int                     { return int(load32(bootCPUs)) }
