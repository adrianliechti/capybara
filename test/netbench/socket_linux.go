package main

import (
	"fmt"
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// Bind only the benchmark sockets. A second NIC can have an address on
// the same subnet as the default route.
func bindInterface(d *net.Dialer, device string) error {
	if _, err := net.InterfaceByName(device); err != nil {
		return err
	}
	d.Control = func(_, _ string, raw syscall.RawConn) error {
		var sockErr error
		if err := raw.Control(func(fd uintptr) { sockErr = unix.BindToDevice(int(fd), device) }); err != nil {
			return err
		}
		return sockErr
	}
	return nil
}

func localStats(conns []*net.TCPConn) (string, error) {
	var total uint32
	for _, c := range conns {
		n, err := tcpRetransmits(c)
		if err != nil {
			return "", err
		}
		total += n
	}
	return fmt.Sprintf(", %d local retransmits", total), nil
}

func tcpRetransmits(c *net.TCPConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var info *unix.TCPInfo
	var sockErr error
	err = raw.Control(func(fd uintptr) {
		info, sockErr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	})
	if err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	return info.Total_retrans, nil
}
