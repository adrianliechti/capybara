//go:build baremetal && (!arm64 || !piwifi)

package main

import (
	"github.com/adrianliechti/capybara/internal/facts"
	"github.com/adrianliechti/capybara/internal/shell"
)

func enableWifi()                {}
func pollWifi(uint64, *uint64)   {}
func wifiCarries() bool          { return false }
func sendWifi([]byte) bool       { return false }
func describeWifi(*facts.Writer) {}

func wifiCommand([]byte) shell.Action {
	commandError("Wi-Fi needs a Raspberry Pi image built with PI_WIFI=on.\n")
	return shell.Continue
}
