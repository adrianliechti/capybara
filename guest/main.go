//go:build ignore

// The launcher of the guests is a static Linux process, which Capybara runs in
// user mode, with no Linux host or helper process. It is built with mola.go,
// timmy.go or both, in the module that has the packages for them.
package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path"
	"strconv"
	"strings"
	"syscall"

	settings "github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/zdisk"
)

// products has the guests that this launcher was built with.
var products = map[string]func(options, roomette.Config) error{}

var compose func(settings.Project) error
var login func(settings.Login) error

type options struct {
	guest            string
	run              string
	args             []string
	env              []string
	volumes          []string // guest disks (including a saved container)
	mounts           []mount  // data shared with a container
	interactive, tty bool
}

type mount struct {
	name   string
	source string
	settings.Mount
}

func parse(c *settings.Config) options {
	o := options{guest: string(c.Kind), run: string(c.Run), interactive: c.Interactive, tty: c.TTY}
	for _, a := range c.Args[:c.ArgCount] {
		o.args = append(o.args, string(a))
	}
	for _, e := range c.Env[:c.EnvCount] {
		o.env = append(o.env, string(e))
	}
	for i, name := range c.Disks[:c.DiskCount] {
		if m := c.Mounts[i]; m.Target != nil {
			root := string(name)
			if m.Bind && !path.IsAbs(root) {
				cwd := os.Getenv("CAPYBARA_CWD")
				if cwd == "" {
					cwd = "/mnt/main"
				}
				root = path.Join(cwd, root)
			}
			o.mounts = append(o.mounts, mount{name: root, Mount: m})
		} else {
			o.volumes = append(o.volumes, string(name))
		}
	}
	switch {
	case o.guest != "":
	case o.run != "" || products["mola"] == nil:
		o.guest = "timmy"
	default:
		o.guest = "mola"
	}
	return o
}

func run() error {
	var c settings.Config
	if problem := c.ParseLaunch([]byte(os.Getenv(settings.ConfigVariable))); problem != "" {
		return errors.New(problem)
	}
	if c.Login.Action != nil {
		if login == nil {
			return errors.New("this image has no Timmy")
		}
		return login(c.Login)
	}
	if c.Project.Action != nil {
		if compose == nil {
			return errors.New("this image has no Timmy")
		}
		return compose(c.Project)
	}
	o := parse(&c)
	start := products[o.guest]
	if start == nil {
		return fmt.Errorf("this image has no %s", o.guest)
	}
	cfg := roomette.Config{
		Kernel:       roomette.Bundle,
		Memory:       int64(c.Memory) << 20,
		CPUs:         c.CPUs,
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
		for _, p := range c.Forwards[:c.ForwardCount] {
			if err := publish(network, p); err != nil {
				return err
			}
		}
		if c.Own {
			if err := serveAllPorts(network); err != nil {
				return err
			}
		}
	}
	return start(o, cfg)
}

func publish(network *roomette.Network, p settings.Forward) error {
	proto := "tcp"
	if p.UDP {
		proto = "udp"
	}
	ip := netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, uint32(p.IP))))
	return network.Publish(proto, net.JoinHostPort(ip.String(), strconv.Itoa(int(p.Host))), p.Guest)
}

type diskUse int

const (
	rawDisk diskUse = iota
	rootDisk
	namedDisk
)

// Ext4 leaves the first 1024 bytes free. This distinguishes a named volume
// from a saved container or a Debian disk, even when they use the same template.
const volumeMark = "Capybara Timmy volume 1\n"

func openVolume(name string, use diskUse) (roomette.Disk, error) {
	f, err := os.OpenFile("/dev/volume/"+name, os.O_RDWR, 0)
	protected := errors.Is(err, syscall.EROFS)
	if protected {
		f, err = os.Open("/dev/volume/" + name)
	}
	if err != nil {
		return roomette.Disk{}, err
	}
	keep := false
	defer func() {
		if !keep {
			f.Close()
		}
	}()
	info, err := f.Stat()
	if err != nil {
		return roomette.Disk{}, err
	}
	if use != rawDisk {
		var head [4096]byte
		if _, err := f.ReadAt(head[:], 0); err != nil {
			return roomette.Disk{}, err
		}
		if head == [4096]byte{} { // a new volume
			if info.Sys().(*syscall.Stat_t).Blocks != 0 {
				return roomette.Disk{}, errors.New("refusing to format a volume with data")
			}
			if info.Size() < 4096<<20 {
				return roomette.Disk{}, errors.New("the guest needs one of at least 4096 MiB")
			}
			template, err := roomette.DataDiskTemplate(roomette.Bundle)
			if err != nil {
				return roomette.Disk{}, err
			}
			if err := roomette.Seed(f, template); err != nil {
				return roomette.Disk{}, fmt.Errorf("the guest needs one of at least 4096 MiB: %w", err)
			}
			if use == namedDisk {
				copy(head[:], volumeMark)
				if _, err := f.WriteAt(head[:512], 0); err != nil {
					return roomette.Disk{}, err
				}
				if err := f.Sync(); err != nil {
					return roomette.Disk{}, err
				}
			}
		} else if use == namedDisk && string(head[:len(volumeMark)]) != volumeMark {
			return roomette.Disk{}, errors.New("not a Timmy named volume, use an empty one")
		} else if use != namedDisk && string(head[:len(volumeMark)]) == volumeMark {
			return roomette.Disk{}, errors.New("use a Timmy named volume with -v or mount=")
		}
	}
	keep = true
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

type containerExit int

func (code containerExit) Error() string {
	return fmt.Sprintf("the container ended with status %d", code)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		// See kernel/revive.go. Go's runtime ends with 2 after a panic.
		status := 1
		// Unsaved commands do not participate in the supervisor's restart
		// policy. Forward their exact status to scripts and SSH clients.
		var code containerExit
		launch := os.Getenv(settings.ConfigVariable)
		if errors.As(err, &code) && (strings.HasPrefix(launch, "run ") || strings.HasPrefix(launch, "compose ")) {
			status = int(code)
		}
		var end *roomette.ExitError
		if errors.As(err, &end) {
			if status = end.Code; status == roomette.ExitRestart {
				status = 3
			}
		}
		os.Exit(status)
	}
}
