//go:build baremetal && !pcmlx5

package main

const connectXInfo = false

func supportsConnectX(uint32) bool   { return false }
func startConnectX(pciDevice) string { return "ConnectX disabled" }

func stopConnectX() {}

func checkNetworkCPU(uint32) {}
