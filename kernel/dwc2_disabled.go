//go:build baremetal && (!arm64 || !piusbc)

package main

func startTypeC() bool { return false }
func describeTypeC()   {}
