//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/block"

func initStorage() (block.Device, string) {
	if !onPC() {
		return &virtioBlock, virtioBlock.init()
	}
	return initPCIStorage()
}

func initLink() string {
	if !onPC() {
		startVirtIO()
		return nic.init()
	}
	startUSB()
	startPS2()
	tellUSB()
	return startPCINIC()
}

// startRandom prepares randomBytes.
func startRandom() {
	if !onPC() {
		rng.init(4, 0)
	}
	hdmi.memory, hdmi.mhz = (frames.Total()+1<<30-1)>>30, frequency()/1000000
}

func randomBytes(b []byte) bool {
	if !onPC() {
		return rng.read(b)
	}
	return hardwareRandomBytes(b)
}

// fixedDrive returns the name of a drive that is part of the machine. It has no
// sectors if it is not there.
func fixedDrive(i int) (string, block.Device) {
	switch {
	case i != 0:
		return "", nil
	case onPC():
		return "nvme", &drive
	}
	return "virtio", &virtioBlock
}
