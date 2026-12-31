//go:build ignore

package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/vsock"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/moby/sys/user"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

func init() { products["timmy"] = startTimmy }

// Timmy's Alpine, with crun, for the architecture that Capybara is built for.
//
//go:embed guest.erofs.zst
var alpine string

// The root of a one-shot container is always temporary, even when its
// named volumes live on disk. The guest's /init mounts the first disk on
// /data. More named volumes have their own mount points.
const timmyInit = `#!/bin/sh
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
/usr/lib/kw/rc
kwbox vsock open 3=%d -- /bin/sh /run/kw-lower/timmy-guest %s %t %t </dev/hvc0 >/dev/hvc0 2>&1
status=$?
/usr/lib/kw/shutdown >/dev/null
# The standard shutdown only handles the first data disk.
for dir in /run/timmy-volume-* /run/timmy-bind-*; do
    if mountpoint -q "$dir"; then
        umount "$dir" || status=1
    fi
done
[ $status != 0 ] || exec /run/kw-lower/bin/busybox poweroff -f
exec /run/kw-lower/bin/busybox halt -f
`

// The guest does what the launcher asks for on descriptor 3, and answers each
// request before the next one. image.json comes last and says that the files of
// the image are complete.
const timmyGuest = `set -eu -o pipefail
umask 022
bundle=$1
interactive=$2
tty=$3
if [ "$bundle" = /data/container ] || [ -s /run/kw-lower/timmy-mounts ]; then
    mountpoint -q /data || { echo "Cannot mount the data disk"; exit 1; }
fi
mkdir -p "$bundle"
if [ "$bundle" = /run/container ]; then
    # Leave 32 MiB for the programs.
    size=$(awk '$1 == "MemAvailable:" { print $2 - 32768 }' /proc/meminfo)
    mount -t tmpfs -o mode=755,size=${size}k tmpfs "$bundle"
fi
cd "$bundle"

# Only the directory files is visible in the container. It never sees the
# guest system, lost+found, or a partial copy after an interrupted first run.
volumes() {
    while read -r tag dir mode; do
        mkdir -p "$dir"
        mount -t virtiofs -o "$mode,nosuid,nodev" "$tag" "$dir"
    done </run/kw-lower/timmy-shares
    while read -r device dir copy; do
        IFS= read -r target
        if [ "$dir" != /data ]; then
            mkdir -p "$dir"
            mount -t ext4 -o noatime,commit=1,buffered_iomap "$device" "$dir"
            kwbox growfs "$device" "$dir"
        fi
        [ ! -L "$dir/files" ] || exit 1
        if [ ! -d "$dir/files" ]; then
            rm -rf "$dir/new"
            if [ "$copy" = true ] && [ -d "rootfs$target" ]; then
                src=$(realpath "rootfs$target")
                case "$src" in
                "$PWD/rootfs/"*) cp -a "$src" "$dir/new" ;;
                *) echo "Cannot copy $target outside the image"; exit 1 ;;
                esac
            else
                mkdir "$dir/new"
            fi
            mv "$dir/new" "$dir/files"
        fi
    done </run/kw-lower/timmy-mounts
}

container() {
    crun --root /run/timmy-runtime/state --cgroup-manager=disabled run --bundle . timmy 3>&-
}
if [ -f image.json ]; then
    stat -c %s image.json >&3
    cat image.json >&3
else
    echo 0 >&3
fi
while read -r request n <&3; do
    case $request in
    unpack)
        rm -rf rootfs image.new
        mkdir rootfs
        # tar goes on after an error, but not without a reader for the next one.
        if ! kwbox vsock open 0=$n -- tar --warning=none --numeric-owner --xattrs --xattrs-include='*' -xf - -C rootfs 2>&1 3>&- | head -n 1; then
            [ $(df -Pk . | awk 'NR == 2 { print $4 }') -gt 1024 ] || echo full >&3
            exit 1
        fi
        ;;
    keep)
        head -c $n <&3 >image.new
        sync
        mv image.new image.json
        sync
        ;;
    manage)
        head -c $n <&3 >/run/timmy-manage
        ;;
    run)
        head -c $n <&3 >config.json
        mkdir -p /run/timmy-runtime/state
        volumes
        status=0
        if [ -f /run/timmy-manage ]; then
            /bin/sh /run/timmy-manage </dev/null &
            manager=$!
        fi
        if [ "$tty" = true ]; then
            container || status=$?
        else
            # crun inherits its descriptors. A pipe keeps the guest console
            # from masquerading as a terminal when no -t was requested.
            if [ "$interactive" = true ]; then
                mkfifo /run/timmy-input
                dd bs=4096 </dev/hvc0 >/run/timmy-input 2>/dev/null 3>&- &
                input=$!
                container </run/timmy-input 2>&1 | cat || status=$?
                kill "$input" 2>/dev/null || true
            else
                container </dev/null 2>&1 | cat || status=$?
            fi
        fi
        if [ -f /run/timmy-manage ]; then
            kill "$manager" 2>/dev/null || true
            wait "$manager" 2>/dev/null || true
        fi
        sync
        echo $status >&3
        read -r _ <&3 || true
        exit $status
        ;;
    esac
    echo ok >&3
done
exit 1
`

// container is what the volume has besides the files of the image.
type container struct {
	Image  string    `json:"image"`
	Config v1.Config `json:"config"`
	Passwd []byte    `json:"passwd"`
	Group  []byte    `json:"group"`
}

func startTimmy(o options, cfg roomette.Config) error {
	return runContainer(o, cfg, nil)
}

func runContainer(o options, cfg roomette.Config, service *instance) error {
	if err := boot(&cfg, alpine, ""); err != nil {
		return err
	}
	bundle := "/run/container"
	if !o.interactive {
		cfg.ConsoleInput = nil
	}
	for _, name := range o.volumes {
		bundle = "/data/container"
		disk, err := openVolume(name, rootDisk)
		if err != nil {
			return fmt.Errorf("volume %s: %w", name, err)
		}
		defer disk.File.Close()
		cfg.Disks = append(cfg.Disks, disk)
	}
	var mounts, shares []byte
	for i, m := range o.mounts {
		if m.Bind {
			source, info, err := share(&cfg, m, i)
			if err != nil {
				return fmt.Errorf("bind %s: %w", m.name, err)
			}
			o.mounts[i].source = source
			shares = append(shares, info...)
			continue
		}
		disk, err := openVolume(m.name, namedDisk)
		if err != nil {
			return fmt.Errorf("volume %s: %w", m.name, err)
		}
		defer disk.File.Close()
		dev, dir := volumePath(len(cfg.Disks))
		o.mounts[i].source = dir + "/files"
		mounts = fmt.Appendf(mounts, "%s %s %t\n%s\n", dev, dir, !m.NoCopy, m.Target)
		cfg.Disks = append(cfg.Disks, disk)
	}
	cfg.InitFiles["timmy-mounts"] = mounts
	cfg.InitFiles["timmy-shares"] = shares
	cfg.Sockets = vsock.New()
	defer cfg.Sockets.Close()
	ln, err := cfg.Sockets.Listen(0)
	if err != nil {
		return err
	}
	host := path.Base(os.Args[0])
	if service != nil {
		host = service.hostname()
	}
	cfg.InitFiles["kw/layer/usr/local/sbin/kw-init"] = fmt.Appendf(nil, timmyInit, ln.Port(), bundle, o.interactive, o.tty)
	cfg.InitFiles["timmy-guest"] = []byte(timmyGuest)
	cfg.InitFiles["timmy-exec"] = execScript
	cfg.InitFiles["timmy-hosts"] = fmt.Appendf(nil, "127.0.0.1 localhost\n::1 localhost\n127.0.1.1 %s\n", host)

	ctx, stop := context.WithCancelCause(context.Background())
	if service != nil {
		cfg.InitFiles["timmy-hosts"] = service.hosts
		defer service.watch(ctx, stop)()
	}
	defer stop(nil)
	status := make(chan int, 1)
	go func() {
		defer close(status)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		g := guest{ctx: ctx, service: service, out: cfg.Console, sockets: cfg.Sockets, control: c, answers: bufio.NewReader(c)}
		if service == nil {
			g.out = os.Stderr // download progress, separate from the container's output
		}
		n, err := g.serve(o, host)
		if err != nil && !errors.Is(err, errGuest) {
			stop(err)
		}
		status <- n
	}()
	err = roomette.Run(ctx, cfg)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	stop(nil)
	cfg.Sockets.Close()
	if n := <-status; n != 0 {
		return containerExit(n)
	}
	return err
}

// errGuest is for a guest that ends early. It has said why on the console.
var (
	errGuest = errors.New("the guest ended")
	errFull  = errors.New("no space left")
)

type guest struct {
	service *instance
	out     io.Writer
	ctx     context.Context
	sockets *vsock.Device
	control net.Conn
	answers *bufio.Reader
}

// serve has the guest run the container and returns its status.
func (g *guest) serve(o options, host string) (int, error) {
	size, err := g.number()
	if err != nil {
		return 0, err
	}
	var c container
	if size != 0 {
		data := make([]byte, size)
		if _, err := io.ReadFull(g.answers, data); err != nil {
			return 0, errGuest
		}
		if err := json.Unmarshal(data, &c); err != nil {
			return 0, err
		}
	}
	if c.Image == "" || o.run != "" {
		if o.run == "" {
			return 0, errors.New("there is no saved container, specify run=IMAGE")
		}
		ref, err := reference.ParseDockerRef(o.run)
		switch {
		case err != nil:
			return 0, fmt.Errorf("run=%s: %w", o.run, err)
		case c.Image == "":
			room := "a larger volume"
			if len(o.volumes) == 0 {
				room = "a volume or more memory"
			}
			if c, err = g.unpack(ref, room); err != nil {
				return 0, err
			}
		case c.Image != ref.String():
			return 0, fmt.Errorf("the volume has a container of %s, use another one for %s", familiar(c.Image), reference.FamiliarString(ref))
		}
	}
	var script []byte
	if s := g.service; s != nil {
		s.apply(&c)
		script = s.manager(c.Config.StopSignal)
	} else if strings.HasPrefix(os.Getenv("CAPYBARA_VM"), "run ") {
		script = []byte(execManager)
	}
	if script != nil {
		if err := g.ask("manage", len(script), script); err != nil {
			return 0, err
		}
		if err := g.done(); err != nil {
			return 0, err
		}
	}
	spec, err := c.spec(o, host)
	if err != nil {
		return 0, err
	}
	if g.service != nil {
		spec.Root.Readonly = g.service.config.ReadOnly
	}
	data, err := json.Marshal(spec)
	if err != nil {
		return 0, err
	}
	if err := g.ask("run", len(data), data); err != nil {
		return 0, err
	}
	if g.service != nil {
		g.service.control <- g.control
	}
	if script != nil {
		go g.acceptExec(spec.Process)
	}
	status, err := g.number()
	fmt.Fprintln(g.control, "ok")
	return status, err
}

// ask sends a request with a number, and what belongs to it.
func (g *guest) ask(request string, n int, data []byte) error {
	if _, err := g.control.Write(append(fmt.Appendf(nil, "%s %d\n", request, n), data...)); err != nil {
		return errGuest
	}
	return nil
}

func (g *guest) number() (int, error) {
	for {
		line, err := g.answers.ReadString('\n')
		if err != nil {
			return 0, errGuest
		}
		if g.service != nil && g.service.notice(line) {
			continue
		}
		return strconv.Atoi(strings.TrimSpace(line))
	}
}

func (g *guest) done() error {
	switch line, _ := g.answers.ReadString('\n'); line {
	case "ok\n":
		return nil
	case "full\n":
		return errFull
	}
	return errGuest
}

// unpack has the guest take the files of an image while they arrive.
func (g *guest) unpack(ref reference.Named, room string) (container, error) {
	c := container{Image: ref.String()}
	short := reference.FamiliarString(ref)
	if os.Getenv("CAPYBARA_NETWORK") != "on" {
		return c, fmt.Errorf("%s has to be downloaded, and there is no network", short)
	}
	fmt.Fprintf(g.out, "Downloading %s\n", short)
	img, err := pull(g.ctx, c.Image)
	if err != nil {
		return c, fmt.Errorf("%s: %w", short, err)
	}
	config, err := img.ConfigFile()
	if err != nil {
		return c, fmt.Errorf("%s: %w", short, err)
	}
	c.Config = config.Config
	ln, err := g.sockets.Listen(0)
	if err != nil {
		return c, err
	}
	defer ln.Close()
	defer context.AfterFunc(g.ctx, func() { ln.Close() })()
	if err := g.ask("unpack", int(ln.Port()), nil); err != nil {
		return c, err
	}
	conn, err := ln.Accept()
	if err != nil {
		return c, errGuest
	}
	to := &stream{Conn: conn}
	// One write of a megabyte takes the guest about as long as a small one.
	w := bufio.NewWriterSize(to, 1<<20)
	err = c.copy(w, img)
	if err == nil {
		err = w.Flush()
	}
	if err != nil && !to.failed {
		return c, fmt.Errorf("%s: %w", short, err)
	}
	conn.Close()
	if err := g.done(); err == errFull {
		return c, fmt.Errorf("%s does not fit, it needs %s", short, room)
	} else if err != nil {
		return c, err
	}
	data, err := json.Marshal(c)
	if err == nil {
		err = g.ask("keep", len(data), data)
	}
	if err == nil {
		err = g.done()
	}
	return c, err
}

// stream remembers whether the guest was what failed. It then says why itself.
type stream struct {
	net.Conn
	failed bool
}

func (s *stream) Write(p []byte) (int, error) {
	n, err := s.Conn.Write(p)
	s.failed = s.failed || err != nil
	return n, err
}

// pull finds an image for this CPU, or else one that Roomette translates. The
// network may need a moment after a start of the machine.
func pull(ctx context.Context, image string) (v1.Image, error) {
	ref, err := name.ParseReference(image)
	if err != nil {
		return nil, err
	}
	options, err := registryOptions(ref.Context().Registry)
	if err != nil {
		return nil, err
	}
	options = append(options, remote.WithContext(ctx))
	var desc *remote.Descriptor
	for try := 0; ; try++ {
		desc, err = remote.Get(ref, options...)
		var refused *transport.Error
		if err == nil || try == 5 || errors.As(err, &refused) || ctx.Err() != nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		return nil, err
	}
	if !desc.MediaType.IsIndex() {
		return desc.Image()
	}
	index, err := desc.ImageIndex()
	if err != nil {
		return nil, err
	}
	list, err := index.IndexManifest()
	if err != nil {
		return nil, err
	}
	platforms := []v1.Platform{{OS: "linux", Architecture: "arm64"}, {OS: "linux", Architecture: "amd64"}}
	if runtime.GOARCH == "amd64" {
		slices.Reverse(platforms)
	}
	for _, want := range platforms {
		for _, d := range list.Manifests {
			if d.Platform != nil && d.Platform.Satisfies(want) {
				return index.Image(d.Digest)
			}
		}
	}
	return nil, errors.New("the image is not for Linux on ARM64 or AMD64")
}

// copy writes the files of all layers as one archive, and keeps the accounts.
func (c *container) copy(w io.Writer, img v1.Image) error {
	files := mutate.Extract(img)
	defer files.Close()
	r := tar.NewReader(io.TeeReader(files, w))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		var keep *[]byte
		switch path.Clean("/" + h.Name) {
		case "/etc/passwd":
			keep = &c.Passwd
		case "/etc/group":
			keep = &c.Group
		}
		if keep != nil && h.Typeflag == tar.TypeReg && h.Size <= 1<<20 {
			if *keep, err = io.ReadAll(r); err != nil {
				return err
			}
		}
	}
	// The rest of the archive, or an error that ended it.
	_, err := io.Copy(w, files)
	return err
}

// These are Timmy's, for a container without other options.
var capabilities = []string{
	"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
	"CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_NET_BIND_SERVICE",
	"CAP_SYS_CHROOT", "CAP_MKNOD", "CAP_AUDIT_WRITE", "CAP_SETFCAP",
}

// spec describes the container to crun, like cli/container.go of Timmy. It has
// the network of the guest.
func (c *container) spec(o options, host string) (*specs.Spec, error) {
	command := c.Config.Cmd
	if len(o.args) != 0 {
		command = o.args
	}
	args := slices.Concat(c.Config.Entrypoint, command)
	if len(args) == 0 {
		return nil, fmt.Errorf("%s has no command, add one with arg=", familiar(c.Image))
	}
	var id specs.User
	caps := &specs.LinuxCapabilities{Bounding: capabilities}
	if c.Config.User != "" {
		u, err := user.GetExecUser(c.Config.User, nil, bytes.NewReader(c.Passwd), bytes.NewReader(c.Group))
		if err != nil {
			return nil, fmt.Errorf("the user %s of %s: %w", c.Config.User, familiar(c.Image), err)
		}
		id.UID, id.GID = uint32(u.Uid), uint32(u.Gid)
		for _, group := range u.Sgids {
			id.AdditionalGids = append(id.AdditionalGids, uint32(group))
		}
	}
	if id.UID == 0 {
		caps.Effective, caps.Permitted = capabilities, capabilities
	}
	cwd := c.Config.WorkingDir
	if cwd == "" {
		cwd = "/"
	}
	spec := &specs.Spec{
		Version:  specs.Version,
		Root:     &specs.Root{Path: "rootfs"},
		Hostname: host,
		Process: &specs.Process{
			Terminal: o.tty, Args: args, Env: c.environment(o.env), Cwd: cwd, User: id,
			Capabilities: caps, NoNewPrivileges: true,
		},
		Mounts: []specs.Mount{
			{Destination: "/proc", Type: "proc", Source: "proc", Options: []string{"nosuid", "noexec", "nodev"}},
			{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "mode=755"}},
			{Destination: "/dev/pts", Type: "devpts", Source: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
			{Destination: "/dev/shm", Type: "tmpfs", Source: "shm", Options: []string{"nosuid", "noexec", "nodev", "mode=1777"}},
			{Destination: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"nosuid", "noexec", "nodev", "ro"}},
			{Destination: "/etc/resolv.conf", Type: "bind", Source: "/etc/resolv.conf", Options: []string{"bind", "ro"}},
			{Destination: "/etc/hosts", Type: "bind", Source: "/run/kw-lower/timmy-hosts", Options: []string{"bind", "ro"}},
		},
		Linux: &specs.Linux{
			Namespaces:    []specs.LinuxNamespace{{Type: specs.MountNamespace}, {Type: specs.UTSNamespace}, {Type: specs.IPCNamespace}, {Type: specs.PIDNamespace}},
			MaskedPaths:   []string{"/proc/kcore", "/proc/keys", "/proc/timer_list"},
			ReadonlyPaths: []string{"/proc/sys", "/proc/sysrq-trigger"},
		},
	}
	if o.tty {
		// Match Capybara's initial terminal. A zero-height pty can make
		// programs open a pager for even a single line of output.
		spec.Process.ConsoleSize = &specs.Box{Height: 24, Width: 80}
	}
	for _, m := range o.mounts {
		opts := []string{"bind", "nodev", "nosuid"}
		if m.ReadOnly {
			opts = append(opts, "ro")
		}
		spec.Mounts = append(spec.Mounts, specs.Mount{
			Destination: string(m.Target), Type: "bind", Source: m.source, Options: opts,
		})
	}
	return spec, nil
}

// Roomette puts the read-only system on vda, followed by the saved root
// (if any), then the named disks in the order in which they were specified.
func volumePath(i int) (device, dir string) {
	letter := 'a' + rune(i)
	dir = "/data"
	if letter != 'b' {
		dir = fmt.Sprintf("/run/timmy-volume-%c", letter)
	}
	return fmt.Sprintf("/dev/vd%c", letter), dir
}

// environment has the variables of the guest's settings replace the image's.
func (c *container) environment(own []string) []string {
	var env []string
	for _, word := range slices.Concat([]string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "TERM=vt100"}, c.Config.Env, own) {
		key, _, _ := strings.Cut(word, "=")
		env = append(slices.DeleteFunc(env, func(old string) bool { return strings.HasPrefix(old, key+"=") }), word)
	}
	return env
}

// familiar is the short name of an image, such as nginx:latest.
func familiar(image string) string {
	if ref, err := reference.ParseDockerRef(image); err == nil {
		return reference.FamiliarString(ref)
	}
	return image
}
