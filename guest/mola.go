//go:build ignore

package main

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/adrianliechti/roomette"
)

func init() { products["mola"] = startMola }

// Mola's Debian for the architecture that Capybara is built for.
//
//go:embed debian.erofs.zst
var debian string

const molaInit = `#!/bin/sh
/usr/lib/kw/rc
if [ -e /sys/class/net/eth0 ]; then
    echo 'nameserver ` + roomette.GatewayIP + `' >/etc/resolv.conf
fi
export TERM=vt100 HOME=/root PS1='mola# '
cd /root
uname -srm
printf 'Debian GNU/Linux '
cat /etc/debian_version

/run/kw-lower/bin/busybox setsid -c /bin/bash --noprofile --norc -i </dev/hvc0 >/dev/hvc0 2>&1
/usr/lib/kw/shutdown
exec /run/kw-lower/bin/busybox poweroff -f
`

func startMola(o options, cfg roomette.Config) error {
	if err := boot(&cfg, debian, molaInit); err != nil {
		return err
	}
	data := true
	for _, name := range o.volumes {
		// Debian keeps the changes to its root on the first volume. A whole
		// disk, such as usb or sata2, stays as it is.
		whole := wholeDisk(name)
		use := rawDisk
		if data && !whole {
			use = rootDisk
		}
		disk, err := openVolume(name, use)
		data = data && whole
		if err != nil {
			return fmt.Errorf("volume %s: %w", name, err)
		}
		defer disk.File.Close()
		cfg.Disks = append(cfg.Disks, disk)
	}
	return roomette.Run(context.Background(), cfg)
}

func wholeDisk(name string) bool {
	kind := strings.TrimRight(name, "23456789")
	return kind == "usb" || kind == "sata" || kind == "scsi"
}
