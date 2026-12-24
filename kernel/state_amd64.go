//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/facts"

func machineName() string {
	if onPC() {
		return "PC"
	}
	return "QEMU microvm"
}

func describeHealth(*facts.Writer) {}
