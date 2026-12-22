//go:build ignore

package main

import _ "embed"

// The Roomette bundle supplies an ARM64 BusyBox. Substitute an x86-64
// build for the interactive AMD64 shell, keeping its applet symlinks.
//
//go:embed busybox
var busyboxAMD64 []byte

func init() { busyboxOverride = busyboxAMD64 }
