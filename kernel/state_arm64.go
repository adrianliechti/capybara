//go:build baremetal

package main

func machineName() string {
	switch board {
	case pi4:
		return "Raspberry Pi 4"
	case pi5:
		return "Raspberry Pi 5"
	}
	return "QEMU virt"
}
