//go:build ignore

// Built from the sibling Roomette module as a static Linux process.
// Capybara runs this program in user mode, with no Linux host or helper process.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/zdisk"
)

// Each launcher includes only the assets selected at build time.
var (
	busyboxOverride []byte                 // AMD64 replaces the bundled ARM64 BusyBox
	debianRoot      string                 // Mola's compressed EROFS image
	addWingman      func(*roomette.Config) // optional read-only tool share
)

const busyboxInit = `#!/bin/busybox sh
export PATH=/bin:/sbin:/usr/bin:/usr/sbin HOME=/ TERM=vt100
/bin/busybox mount -t devtmpfs devtmpfs /dev
/bin/busybox mount -t proc proc /proc
/bin/busybox mount -t sysfs sysfs /sys
/bin/busybox ip link set lo up
if [ -e /sys/class/net/eth0 ]; then
    /bin/busybox ip link set eth0 up
    /bin/busybox ip addr replace ` + roomette.GuestIP + `/24 dev eth0
    /bin/busybox ip route replace default via ` + roomette.GatewayIP + `
    /bin/busybox mkdir -p /etc
    echo 'nameserver ` + roomette.GatewayIP + `' >/etc/resolv.conf
fi
/bin/busybox uname -srm
export PS1='linux# '
/bin/busybox setsid -c /bin/busybox sh -i </dev/hvc0 >/dev/hvc0 2>&1
exec /bin/busybox poweroff -f
`

const debianSetup = `#!/bin/sh
/usr/lib/kw/rc
if [ -e /sys/class/net/eth0 ]; then
    echo 'nameserver ` + roomette.GatewayIP + `' >/etc/resolv.conf
fi
export TERM=vt100 HOME=/root PS1='debian# '
cd /root
uname -srm
printf 'Debian GNU/Linux '
cat /etc/debian_version
`

const debianShell = `
/run/kw-lower/bin/busybox setsid -c /bin/bash --noprofile --norc -i </dev/hvc0 >/dev/hvc0 2>&1
/usr/lib/kw/shutdown
exec /run/kw-lower/bin/busybox poweroff -f
`

func run() error {
	cfg := roomette.Config{
		Kernel:       roomette.Bundle,
		Memory:       128 << 20,
		Console:      os.Stdout,
		ConsoleInput: os.Stdin,
		InitFiles:    map[string][]byte{"init": []byte(busyboxInit)},
	}
	if busyboxOverride != nil {
		cfg.InitFiles["bin/busybox"] = busyboxOverride
	}
	if os.Getenv("CAPYBARA_NETWORK") == "on" {
		network, err := roomette.NewNetwork(context.Background())
		if err != nil {
			return err
		}
		defer network.Close()
		cfg.Network = network
	}
	if os.Getenv("CAPYBARA_GUEST") == "debian" {
		if err := configureDebian(&cfg); err != nil {
			return err
		}
	}
	return roomette.Run(context.Background(), cfg)
}

func configureDebian(cfg *roomette.Config) error {
	if debianRoot == "" {
		return errors.New("Debian image missing. Start Capybara with task run:debian")
	}
	image, err := zdisk.Open(strings.NewReader(debianRoot), int64(len(debianRoot)))
	if err != nil {
		return err
	}
	cfg.Memory = 256 << 20
	cfg.Disks = []roomette.Disk{{Image: image, Size: image.Size()}}
	cfg.InitFiles = map[string][]byte{
		"kw/layer/usr/local/sbin/":        nil,
		"kw/layer/usr/local/sbin/kw-init": []byte(debianSetup + debianShell),
		"etc/inittab":                     []byte("::sysinit:/bin/sh /rescue\n"),
		"rescue":                          []byte("cat /run/kw-base /run/kw-overlay.msg 2>/dev/null\nexec /bin/busybox halt -f\n"),
	}
	if addWingman != nil {
		addWingman(cfg)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
