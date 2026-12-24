//go:build baremetal

package main

func machineName() string {
	if onPC() {
		return "PC"
	}
	return "QEMU microvm"
}
