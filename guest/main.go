//go:build ignore

// Built from the sibling Roomette module as a static Linux process.
// Capybara runs this program in user mode, with no Linux host or helper process.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/zdisk"
)

// Each launcher includes only the assets selected at build time.
var (
	busyboxOverride []byte // AMD64 replaces the bundled ARM64 BusyBox
	debianRoot      string // Mola's compressed EROFS image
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

// options come from the text that describes the guest to Capybara. See
// internal/guest in its source. The kernel has checked it.
type options struct {
	debian  bool
	memory  int64
	cpus    int
	volumes []string
	ports   [][2]string // of Capybara and the guest
	own     bool        // the address is the guest's alone
}

func parse(text string) (options, error) {
	o := options{debian: debianRoot != "", memory: 256, cpus: 1}
	for _, word := range strings.Fields(text) {
		key, value, _ := strings.Cut(word, "=")
		var err error
		switch key {
		case "guest":
			o.debian = value == "debian"
		case "memory":
			o.memory, err = strconv.ParseInt(value, 10, 32)
		case "cpus":
			o.cpus, err = strconv.Atoi(value)
		case "disk":
			o.volumes = append(o.volumes, value)
		case "forward":
			host, to, _ := strings.Cut(value, ":")
			o.ports = append(o.ports, [2]string{host, to})
		case "network":
			o.own = value == "own"
		case "address":
			o.own = true
		}
		if err != nil {
			return o, fmt.Errorf("%s: %w", word, err)
		}
	}
	return o, nil
}

func run() error {
	o, err := parse(os.Getenv("CAPYBARA_VM"))
	if err != nil {
		return err
	}
	cfg := roomette.Config{
		Kernel:       roomette.Bundle,
		Memory:       o.memory << 20,
		CPUs:         o.cpus,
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
		for _, p := range o.ports {
			port, err := strconv.ParseUint(p[1], 10, 16)
			if err != nil {
				return err
			}
			if err := network.Publish("tcp", "0.0.0.0:"+p[0], uint16(port)); err != nil {
				return err
			}
		}
		if o.own {
			if err := serveAllPorts(network); err != nil {
				return err
			}
		}
	}
	if o.debian {
		if err := configureDebian(&cfg); err != nil {
			return err
		}
	}
	data := o.debian
	for _, name := range o.volumes {
		// Debian keeps the changes to its root on the first volume. A whole
		// disk, such as usb or sata2, stays as it is.
		kind := strings.TrimRight(name, "23456789")
		whole := kind == "usb" || kind == "sata"
		disk, err := openVolume(name, data && !whole)
		data = data && whole
		if err != nil {
			return fmt.Errorf("volume %s: %w", name, err)
		}
		defer disk.File.Close()
		cfg.Disks = append(cfg.Disks, disk)
	}
	return roomette.Run(context.Background(), cfg)
}

func openVolume(name string, data bool) (roomette.Disk, error) {
	f, err := os.OpenFile("/dev/volume/"+name, os.O_RDWR, 0)
	protected := errors.Is(err, syscall.EROFS)
	if protected {
		f, err = os.Open("/dev/volume/" + name)
	}
	if err != nil {
		return roomette.Disk{}, err
	}
	info, err := f.Stat()
	if err != nil {
		return roomette.Disk{}, err
	}
	if data {
		var head [4096]byte
		if _, err := f.ReadAt(head[:], 0); err != nil {
			return roomette.Disk{}, err
		}
		if head == [4096]byte{} { // a new volume
			template, err := roomette.DataDiskTemplate(roomette.Bundle)
			if err != nil {
				return roomette.Disk{}, err
			}
			if err := roomette.Seed(f, template); err != nil {
				return roomette.Disk{}, fmt.Errorf("Debian needs a volume of at least 4096 MiB: %w", err)
			}
		}
	}
	return roomette.Disk{File: f, Size: info.Size(), ReadOnly: protected}, nil
}

func configureDebian(cfg *roomette.Config) error {
	if debianRoot == "" {
		return errors.New("this image has no Debian")
	}
	image, err := zdisk.Open(strings.NewReader(debianRoot), int64(len(debianRoot)))
	if err != nil {
		return err
	}
	cfg.Disks = []roomette.Disk{{Image: image, Size: image.Size()}}
	cfg.InitFiles = map[string][]byte{
		"kw/layer/usr/local/sbin/":        nil,
		"kw/layer/usr/local/sbin/kw-init": []byte(debianSetup + debianShell),
		"etc/inittab":                     []byte("::sysinit:/bin/sh /rescue\n"),
		"rescue":                          []byte("cat /run/kw-base /run/kw-overlay.msg 2>/dev/null\nexec /bin/busybox halt -f\n"),
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		// See kernel/revive.go. Go's runtime ends with 2 after a panic.
		status := 1
		var end *roomette.ExitError
		if errors.As(err, &end) {
			if status = end.Code; status == roomette.ExitRestart {
				status = 3
			}
		}
		os.Exit(status)
	}
}
