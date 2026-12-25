//go:build ignore

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/files"
	settings "github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/roomette"
	"github.com/compose-spec/compose-go/v2/types"
)

func init() { compose = runCompose }

const sysControl, projectControl = 0x4350, 8

func (p *composePlan) reserve() error {
	data := []byte(p.resources)
	var reply [256]byte
	n, _, errno := syscall.RawSyscall6(sysControl, projectControl, 0, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)), uintptr(p.external), uintptr(unsafe.Pointer(&reply[0])))
	runtime.KeepAlive(data)
	if errno != 0 {
		return errno
	}
	if n != 0 {
		return errors.New(string(reply[:n]))
	}
	return nil
}

// Each service has a Linux guest, its own network interface, and separate
// readiness notifications. Only the supervisor owns and closes the LANs.
type instance struct {
	*servicePlan
	id                               int
	network                          *roomette.Network
	hosts                            []byte
	ctx                              context.Context
	cancel                           context.CancelFunc
	control                          chan net.Conn
	started, checked, complete, done chan struct{}
	healthy                          atomic.Bool
	output                           serviceOutput
}

func (s *instance) stage(stage int) {
	syscall.RawSyscall6(sysControl, projectControl, uintptr(s.id), uintptr(stage), 0, 0, 0)
}

func (s *instance) notice(line string) bool {
	switch line {
	case "running\n":
		s.stage(settings.ServiceRunning)
		select {
		case <-s.started:
		default:
			close(s.started)
		}
	case "healthy\n", "unhealthy\n":
		ok := line == "healthy\n"
		s.healthy.Store(ok)
		if ok {
			s.stage(settings.ServiceHealthy)
		} else {
			s.stage(settings.ServiceUnhealthy)
		}
		select {
		case <-s.checked:
		default:
			close(s.checked)
		}
	default:
		return false
	}
	fmt.Fprint(&s.output, line)
	return true
}

func runCompose(cmd settings.Project) error {
	if cmd.Exec != nil {
		return waitExec()
	}
	ctx := context.Background()
	p, err := loadProject(ctx, files.Control, cmd)
	if err != nil {
		return err
	}
	if string(cmd.Action) == "config" {
		if cmd.Quiet {
			return nil
		}
		if cmd.List != nil {
			for _, name := range p.project.ServiceNames() {
				if string(cmd.List) == "--images" {
					fmt.Println(p.project.Services[name].Image)
				} else {
					fmt.Println(name)
				}
			}
			return nil
		}
		body, err := p.project.MarshalYAML()
		if err == nil {
			_, err = os.Stdout.Write(body)
		}
		return err
	}
	if os.Getenv("CAPYBARA_NETWORK") != "on" {
		return errors.New("Compose needs a network to pull images")
	}
	if err := p.reserve(); err != nil {
		return err
	}
	services := make([]*instance, 0, len(p.services))
	byName := make(map[string]*instance)
	lan := make(map[string]*roomette.Network)
	for i, plan := range p.services {
		root := lan[plan.lan]
		if root == nil {
			policy := roomette.NetworkDefault
			if p.project.Networks[plan.lan].Internal {
				policy = roomette.NetworkIsolated
			}
			root, err = roomette.NewNetworkWithPolicy(ctx, policy)
			if err != nil {
				return err
			}
			defer root.Close()
			lan[plan.lan] = root
		}
		network, err := root.Join(plan.names...)
		if err != nil {
			return err
		}
		for _, port := range plan.forwards {
			if err := publish(network, port); err != nil {
				return fmt.Errorf("%s: %w", plan.config.Name, err)
			}
		}
		parent, cancel := context.WithCancel(ctx)
		defer cancel()
		s := &instance{servicePlan: plan, id: i + 1, network: network, ctx: parent, cancel: cancel,
			started: make(chan struct{}), checked: make(chan struct{}), complete: make(chan struct{}), done: make(chan struct{})}
		s.output.prefix = []byte(plan.config.Name + " | ")
		services = append(services, s)
		byName[s.config.Name] = s
	}
	// Some images don't consult DNS for the local hostname. Also supply
	// /etc/hosts, including aliases of peers on this network only.
	for _, s := range services {
		s.hosts = []byte("127.0.0.1 localhost\n::1 localhost\n")
		for _, other := range services {
			if other.lan == s.lan {
				s.hosts = fmt.Appendf(s.hosts, "%s %s\n", other.network.IP(), strings.Join(other.names, " "))
			}
		}
	}
	interrupt := make(chan struct{})
	go func() {
		var b [128]byte
		for {
			n, err := os.Stdin.Read(b[:])
			if bytes.IndexByte(b[:n], 3) >= 0 {
				close(interrupt)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	type result struct {
		service string
		err     error
	}
	exits := make(chan result, len(services))
	for _, s := range services {
		go func() {
			err := s.run(byName)
			if err != nil {
				s.stage(settings.ServiceFailed)
				err = fmt.Errorf("%s: %w", s.config.Name, err)
			} else {
				s.stage(settings.ServiceExited)
				close(s.complete)
			}
			s.output.flush()
			close(s.done)
			exits <- result{s.config.Name, err}
		}()
	}
	for range services {
		select {
		case <-interrupt:
		case end := <-exits:
			if end.err == nil && string(cmd.ExitFrom) != end.service {
				continue
			}
			err = end.err
		}
		for _, s := range slices.Backward(services) {
			s.cancel()
			<-s.done
		}
		return err
	}
	return nil
}

// Wait for all prerequisites concurrently. A failed health check must
// surface even if another dependency is still starting or running a job.
func (s *instance) waitFor(ctx context.Context, dep types.ServiceDependency) error {
	ready := s.started
	switch dep.Condition {
	case types.ServiceConditionHealthy:
		ready = s.checked
	case types.ServiceConditionCompletedSuccessfully:
		ready = s.complete
	}
	select {
	case <-ctx.Done():
		return nil
	case <-ready:
	case <-s.done:
		select {
		case <-ready:
		default:
			if dep.Required {
				return fmt.Errorf("dependency %s exited before %s", s.config.Name, dep.Condition)
			}
		}
	}
	if dep.Required && ready == s.checked && !s.healthy.Load() {
		return fmt.Errorf("dependency %s is unhealthy", s.config.Name)
	}
	return nil
}

func (s *instance) run(all map[string]*instance) error {
	wait := make(chan error, len(s.config.DependsOn))
	count := 0
	for name, dep := range s.config.DependsOn {
		if peer := all[name]; peer != nil {
			count++
			go func() { wait <- peer.waitFor(s.ctx, dep) }()
		}
	}
	for range count {
		if err := <-wait; err != nil {
			return err
		}
	}
	c := s.config
	o := options{guest: "timmy", run: c.Image, tty: c.Tty, env: c.Environment.ToMapping().Values()}
	for _, v := range s.volumes {
		o.mounts = append(o.mounts, mount{name: v.name, Mount: v.Mount})
	}
	cfg := roomette.Config{Kernel: roomette.Bundle, CPUs: s.cpus, Memory: int64(s.memory) << 20, Network: s.network, Console: &s.output}
	policy, retries, limited := strings.Cut(c.Restart, ":")
	maxRetries, _ := strconv.Atoi(retries)
	for attempt := 0; s.ctx.Err() == nil; attempt++ {
		s.stage(settings.ServiceStarting)
		s.control = make(chan net.Conn, 1)
		err := runContainer(o, cfg, s)
		if s.ctx.Err() != nil {
			return nil
		}
		switch policy {
		case "always", "unless-stopped":
		case "on-failure":
			if err == nil || limited && attempt >= maxRetries {
				return err
			}
		default:
			return err
		}
		if err != nil {
			fmt.Fprintln(&s.output, err)
		}
		fmt.Fprintln(&s.output, "restarting")
		select {
		case <-s.ctx.Done():
			return nil
		case <-time.After(time.Second << min(attempt, 5)):
		}
	}
	return nil
}

func (s *instance) hostname() string {
	return cmp.Or(s.config.Hostname, s.config.ContainerName, s.config.Name)
}

func (s *instance) apply(c *container) {
	service := s.config
	if service.Entrypoint != nil {
		c.Config.Entrypoint = service.Entrypoint
		c.Config.Cmd = nil
	}
	if service.Command != nil {
		c.Config.Cmd = service.Command
	}
	c.Config.User = cmp.Or(service.User, c.Config.User)
	c.Config.WorkingDir = cmp.Or(service.WorkingDir, c.Config.WorkingDir)
	c.Config.Env = slices.DeleteFunc(c.Config.Env, func(value string) bool {
		key, _, _ := strings.Cut(value, "=")
		v, exists := service.Environment[key]
		return exists && v == nil
	})
}

// The control channel stays in the supervising guest shell. Containers
// cannot consume stop requests or impersonate readiness messages.
func (s *instance) watch(ctx context.Context, cancel context.CancelCauseFunc) func() bool {
	control := s.control
	grace := 10 * time.Second
	if d := s.config.StopGracePeriod; d != nil {
		grace = time.Duration(*d)
	}
	return context.AfterFunc(s.ctx, func() {
		s.stage(settings.ServiceStopping)
		select {
		case conn := <-control:
			timer := time.AfterFunc(grace, func() { cancel(context.DeadlineExceeded) })
			defer timer.Stop()
			fmt.Fprintln(conn, "stop")
			<-ctx.Done()
		default:
			// Nothing to signal during an image download.
			cancel(context.Canceled)
		}
	})
}

func shellArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func durationOr(d *types.Duration, fallback time.Duration) time.Duration {
	if d != nil && *d > 0 {
		return time.Duration(*d)
	}
	return fallback
}

func (s *instance) manager(imageSignal string) []byte {
	const crun = "crun --root /run/timmy-runtime/state --cgroup-manager=disabled"
	signal := cmp.Or(s.config.StopSignal, imageSignal, "TERM")
	b := fmt.Appendf(nil, `until %s state timmy 2>/dev/null | grep -q '"running"'; do sleep 0.05; done
echo running >&3
`, crun)
	if h := s.config.HealthCheck; hasHealthCheck(h) {
		test := []string(h.Test[1:])
		if h.Test[0] == "CMD-SHELL" {
			test = []string{"/bin/sh", "-c", strings.Join(test, " ")}
		}
		retries := uint64(3)
		if h.Retries != nil && *h.Retries > 0 {
			retries = *h.Retries
		}
		interval := durationOr(h.Interval, 30*time.Second)
		start := durationOr(h.StartPeriod, 0)
		startInterval := durationOr(h.StartInterval, min(5*time.Second, interval))
		timeout := durationOr(h.Timeout, 30*time.Second)
		b = fmt.Appendf(b, `probe() {
    failures=0
    status=starting
    end=$(( $(cut -d. -f1 /proc/uptime) + %d ))
    while true; do
        if [ "$status" = starting ] && [ "$(cut -d. -f1 /proc/uptime)" -lt "$end" ]; then
            sleep %.3f
        else
            sleep %.3f
        fi
        if timeout -s KILL %d %s exec timmy`,
			(start+time.Second-1)/time.Second, max(0.01, startInterval.Seconds()), max(0.01, interval.Seconds()), (timeout+time.Second-1)/time.Second, crun)
		for _, part := range test {
			b = fmt.Appendf(b, " %s", shellArg(part))
		}
		b = fmt.Appendf(b, ` </dev/null >/dev/null 2>&1 3>&-; then
            failures=0
            if [ "$status" != healthy ]; then status=healthy; echo healthy >&3; fi
        elif [ "$status" != starting ] || [ "$(cut -d. -f1 /proc/uptime)" -ge "$end" ]; then
            failures=$((failures+1))
            if [ "$failures" -ge %d ] && [ "$status" != unhealthy ]; then status=unhealthy; echo unhealthy >&3; fi
        fi
    done
}
probe &
probe_pid=$!
trap 'kill "$probe_pid" 2>/dev/null; exit' TERM EXIT
`, retries)
	}
	return fmt.Appendf(b, execManager+`if [ "$request" = stop ]; then
    %s kill timmy %s 3>&-
fi
`, crun, shellArg(signal))
}

// Console writes may split UTF-8, CRLF and lines across buffers.
type serviceOutput struct {
	mu           sync.Mutex
	prefix, line []byte
}

func (w *serviceOutput) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ch := range data {
		if len(w.line) == 0 {
			w.line = append(w.line, w.prefix...)
		}
		w.line = append(w.line, ch)
		if ch == '\n' || len(w.line) >= 4096 {
			w.flush()
		}
	}
	return len(data), nil
}

func (w *serviceOutput) flush() {
	if len(w.line) != 0 {
		os.Stdout.Write(w.line)
		w.line = w.line[:0]
	}
}
