//go:build baremetal

package main

const xControllers = 8

func startControllers() bool { return startPCIControllers() }
