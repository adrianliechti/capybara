//go:build ignore

// The launcher of the guests is a static Linux process, which Capybara runs in
// user mode, with no Linux host or helper process. It is built with mola.go,
// timmy.go or both, in the module that has the packages for them.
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

// products has the guests that this launcher was built with.
var products = map[string]func(options, roomette.Config) error{}

// options come from the text that describes the guest to Capybara. See
// internal/guest in its source. The kernel has checked it.
type options struct {
	guest   string
	run     string // the image of a container
	args    []string
	env     []string
	memory  int64
	cpus    int
	volumes []string
	ports   [][2]string // of Capybara and the guest
	own     bool        // the address is the guest's alone
}

func parse(text string) (options, error) {
	o := options{memory: 256, cpus: 1}
	for _, word := range strings.Fields(text) {
		key, value, _ := strings.Cut(word, "=")
		var err error
		switch key {
		case "guest":
			o.guest = value
		case "run":
			o.run = value
		case "arg":
			o.args = append(o.args, value)
		case "env":
			o.env = append(o.env, value)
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
	switch {
	case o.guest != "":
	case o.run != "" || products["mola"] == nil:
		o.guest = "timmy"
	default:
		o.guest = "mola"
	}
	return o, nil
}

func run() error {
	o, err := parse(os.Getenv("CAPYBARA_VM"))
	if err != nil {
		return err
	}
	start := products[o.guest]
	if start == nil {
		return fmt.Errorf("this image has no %s", o.guest)
	}
	cfg := roomette.Config{
		Kernel:       roomette.Bundle,
		Memory:       o.memory << 20,
		CPUs:         o.cpus,
		Console:      os.Stdout,
		ConsoleInput: os.Stdin,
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
	return start(o, cfg)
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
	if data { // the guest keeps the changes to its root there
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
				return roomette.Disk{}, fmt.Errorf("the guest needs one of at least 4096 MiB: %w", err)
			}
		}
	}
	return roomette.Disk{File: f, Size: info.Size(), ReadOnly: protected}, nil
}

// boot has Linux start from a compressed EROFS image and run init there.
func boot(cfg *roomette.Config, image, init string) error {
	root, err := zdisk.Open(strings.NewReader(image), int64(len(image)))
	if err != nil {
		return err
	}
	cfg.Disks = []roomette.Disk{{Image: root, Size: root.Size()}}
	cfg.InitFiles = map[string][]byte{
		"kw/layer/usr/local/sbin/":        nil,
		"kw/layer/usr/local/sbin/kw-init": []byte(init),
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
