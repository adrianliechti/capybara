//go:build !linux

package main

import (
	"fmt"
	"net"
)

func bindInterface(*net.Dialer, string) error {
	return fmt.Errorf("interface selection requires a Linux peer")
}

func localStats([]*net.TCPConn) (string, error) { return "", nil }
