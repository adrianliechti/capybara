//go:build ignore

package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	settings "github.com/adrianliechti/capybara/internal/guest"
	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/tree"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/distribution/reference"
)

// The launcher reads only explicit project inputs. In particular, no
// environment variables of the launcher take part in Compose interpolation.
const composeLimit = 256 << 10

type composePlan struct {
	project   *types.Project
	services  []*servicePlan // dependencies first
	resources string
	external  uint64 // bit set for each volume that must exist
}

type servicePlan struct {
	config       types.ServiceConfig
	memory, cpus int
	lan          string
	names        []string
	forwards     []settings.Forward
	volumes      []serviceVolume
}

type serviceVolume struct {
	name string
	settings.Mount
}

func projectFile(store files.FS, file string) (string, []byte, error) {
	candidates := []string{file}
	search := file == "" || strings.HasSuffix(file, "/")
	if search {
		candidates = []string{file + "compose.yaml", file + "compose.yml", file + "docker-compose.yaml", file + "docker-compose.yml"}
	}
	for _, name := range candidates {
		name, err := files.Path(name)
		if err != nil {
			return "", nil, err
		}
		data, err := store.ReadFile(name, composeLimit)
		if search && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", name, err)
		}
		return name, data, nil
	}
	return "", nil, errors.New("no Compose file in this directory, upload compose.yaml or use -f FILE")
}

// Report unsupported settings before creating any disks or starting a
// partial project. In particular don't silently drop security restrictions.
var supported = []tree.Path{
	"name", "version", "volumes.*.name", "volumes.*.external", "volumes.*.driver", "volumes.*.labels.*",
	"networks.*.name", "networks.*.internal", "networks.*.driver", "networks.*.labels.*",
	"services.*.image", "services.*.entrypoint", "services.*.command", "services.*.profiles",
	"services.*.environment.*", "services.*.env_file.[].*", "services.*.hostname", "services.*.container_name",
	"services.*.user", "services.*.working_dir", "services.*.tty", "services.*.read_only",
	"services.*.restart", "services.*.stop_signal", "services.*.stop_grace_period", "services.*.pull_policy",
	"services.*.cpus", "services.*.mem_limit", "services.*.deploy.resources.limits.cpus", "services.*.deploy.resources.limits.memory",
	"services.*.depends_on.*.*", "services.*.healthcheck.*", "services.*.labels.*",
	"services.*.networks.*.aliases", "services.*.ports.[].*", "services.*.expose",
	"services.*.volumes.[].type", "services.*.volumes.[].target", "services.*.volumes.[].source",
	"services.*.volumes.[].read_only", "services.*.volumes.[].volume.nocopy", "services.*.volumes.[].bind.create_host_path",
}

func loadProject(ctx context.Context, store files.FS, cmd settings.Project) (*composePlan, error) {
	name, data, err := projectFile(store, string(cmd.File))
	if err != nil {
		return nil, err
	}
	dir := path.Dir(name)
	env := types.Mapping{}
	if b, err := store.ReadFile(path.Join(dir, ".env"), composeLimit); err == nil {
		env, err = dotenv.Parse(bytes.NewReader(b))
		if err != nil {
			return nil, fmt.Errorf(".env: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	var id [48]byte
	n := cmd.ID(id[:])
	projectName := string(id[len("compose-"):n])
	if cmd.Name == nil && env["COMPOSE_PROJECT_NAME"] != "" {
		projectName = env["COMPOSE_PROJECT_NAME"]
	}
	details := types.ConfigDetails{
		WorkingDir: dir, Environment: env, ConfigFiles: []types.ConfigFile{{Filename: name, Content: data}},
	}
	var unsupported []loader.UnsupportedAttribute
	project, err := loader.LoadWithContext(ctx, details, func(o *loader.Options) {
		o.SetProjectName(projectName, cmd.Name != nil || env["COMPOSE_PROJECT_NAME"] != "")
		o.ResolvePaths = false
		o.SkipInclude, o.SkipExtends = true, true
		o.SkipResolveEnvironment, o.SkipResolveLabels = true, true
		for _, service := range cmd.Services[:cmd.Count] {
			o.SelectedServices = append(o.SelectedServices, string(service))
		}
	}, loader.WithSupportedAttributes(supported, func(found []loader.UnsupportedAttribute) { unsupported = found }))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(project.Services) == 0 || len(project.Services) > settings.MaxServices {
		return nil, fmt.Errorf("a project needs 1 to %d active services", settings.MaxServices)
	}
	if cmd.ExitFrom != nil {
		if _, ok := project.Services[string(cmd.ExitFrom)]; !ok {
			return nil, fmt.Errorf("no active service %s for --exit-code-from", cmd.ExitFrom)
		}
	}
	for _, key := range project.ServiceNames() {
		service := project.Services[key]
		if err := serviceEnvironment(store, dir, project.Environment, &service); err != nil {
			return nil, fmt.Errorf("service %s: %w", key, err)
		}
		project.Services[key] = service
	}
	project.WorkingDir = dir
	plan, err := planProject(project)
	if err == nil && len(unsupported) > 0 {
		return nil, fmt.Errorf("unsupported Compose setting %s", unsupported[0].Path)
	}
	return plan, err
}

func serviceEnvironment(store files.FS, dir string, project types.Mapping, s *types.ServiceConfig) error {
	env := types.Mapping{}
	for _, file := range s.EnvFiles {
		file.Path = strings.TrimPrefix(file.Path, "./")
		if !fs.ValidPath(file.Path) || file.Path == "." {
			return fmt.Errorf("env_file %q must be inside the project directory", file.Path)
		}
		data, err := store.ReadFile(path.Join(dir, file.Path), composeLimit)
		if err != nil {
			if !bool(file.Required) && errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		if file.Format != "" {
			return fmt.Errorf("unsupported env_file format %s", file.Format)
		}
		values, err := dotenv.ParseWithLookup(bytes.NewReader(data), func(key string) (string, bool) {
			if v, ok := project[key]; ok {
				return v, true
			}
			v, ok := env[key]
			return v, ok
		})
		if err != nil {
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		maps.Copy(env, values)
	}
	s.Environment = env.ToMappingWithEquals().OverrideBy(s.Environment.Resolve(project.Resolve))
	s.EnvFiles = nil
	return nil
}

// planProject validates the full project before requesting ports or creating
// volumes. A stable order also makes starting, stopping and logs predictable.
func planProject(p *types.Project) (*composePlan, error) {
	plan := &composePlan{project: p}
	visited := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if done, ok := visited[name]; ok {
			if !done {
				return fmt.Errorf("circular dependency on %s", name)
			}
			return nil
		}
		c, ok := p.Services[name]
		if !ok {
			return fmt.Errorf("no service %s", name)
		}
		visited[name] = false
		for _, dep := range slices.Sorted(maps.Keys(c.DependsOn)) {
			d := c.DependsOn[dep]
			target, ok := p.Services[dep]
			if !ok && !d.Required {
				continue
			}
			if err := visit(dep); err != nil {
				return err
			}
			if d.Condition == types.ServiceConditionHealthy && !hasHealthCheck(target.HealthCheck) {
				return fmt.Errorf("service %s requires a healthcheck on %s", name, dep)
			}
		}
		s, err := prepareService(p, c)
		if err != nil {
			return fmt.Errorf("service %s: %w", name, err)
		}
		plan.services = append(plan.services, s)
		visited[name] = true
		return nil
	}
	for _, name := range p.ServiceNames() {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	var resources strings.Builder
	resources.WriteString("run=compose")
	count, mem := 0, 0
	used := map[string]string{}
	writable := map[string]bool{}
	for _, s := range plan.services {
		for _, v := range s.volumes {
			if v.Bind && !v.ReadOnly {
				writable[v.name] = true
			}
		}
	}
	for _, s := range plan.services {
		mem += s.memory
		fmt.Fprintf(&resources, " arg=%s", s.config.Name)
		for _, port := range s.config.Ports {
			fmt.Fprintf(&resources, " forward=%s", forwardSpec(port))
		}
		for i, v := range s.volumes {
			if prev, ok := used[v.name]; ok {
				if v.Bind {
					continue
				}
				return nil, fmt.Errorf("volume %s is already mounted by %s, use one guest per volume", v.name, prev)
			}
			used[v.name] = s.config.Name
			if p.Volumes[s.config.Volumes[i].Source].External {
				plan.external |= 1 << count
			}
			fmt.Fprintf(&resources, " mount=%s:/%d", v.name, count)
			if v.Bind && !writable[v.name] {
				resources.WriteString(":ro")
			}
			count++
		}
	}
	fmt.Fprintf(&resources, " memory=%d", mem)
	plan.resources = resources.String()
	var check settings.Config
	if problem := check.ParseProject([]byte(plan.resources)); problem != "" {
		return nil, errors.New(problem)
	}
	return plan, nil
}

func forwardSpec(p types.ServicePortConfig) string {
	ip := ""
	if p.HostIP != "" {
		ip = p.HostIP + ":"
	}
	return fmt.Sprintf("%s%s:%d/%s", ip, p.Published, p.Target, cmp.Or(p.Protocol, "tcp"))
}

func hasHealthCheck(h *types.HealthCheckConfig) bool {
	return h != nil && !h.Disable && len(h.Test) > 1 && h.Test[0] != "NONE"
}

func prepareService(p *types.Project, c types.ServiceConfig) (*servicePlan, error) {
	switch {
	case c.Image == "" || c.Build != nil:
		return nil, errors.New("use a published image, building is unavailable")
	case c.Extends != nil || len(c.PreStart)+len(c.PostStart)+len(c.PreStop) != 0:
		return nil, errors.New("extends and lifecycle hooks are unsupported")
	case len(c.Configs)+len(c.Secrets)+len(c.VolumesFrom)+len(c.Tmpfs) != 0:
		return nil, errors.New("use named volumes for service files")
	case c.Privileged || len(c.Devices)+len(c.SecurityOpt)+len(c.CapAdd)+len(c.CapDrop) != 0 || c.Pid != "" || c.Ipc != "" || c.UseAPISocket:
		return nil, errors.New("unsupported privileges, host namespaces or devices")
	case len(c.Networks) > 1 || c.NetworkMode != "" || len(c.Links)+len(c.ExtraHosts)+len(c.DNS) != 0:
		return nil, errors.New("use one Compose network per service and network aliases")
	case c.StdinOpen:
		return nil, errors.New("interactive input is only available with timmy run -i")
	case c.GetScale() != 1:
		return nil, errors.New("one instance per service is supported")
	case c.PullPolicy != "" && c.PullPolicy != "always" && c.PullPolicy != "missing" && c.PullPolicy != "if_not_present":
		return nil, errors.New("services need a registry pull")
	case c.StopGracePeriod != nil && (*c.StopGracePeriod < 0 || time.Duration(*c.StopGracePeriod) > 10*time.Minute):
		return nil, errors.New("stop_grace_period must be between 0 and 10m")
	}
	if _, err := reference.ParseDockerRef(c.Image); err != nil {
		return nil, err
	}
	if c.HealthCheck != nil && !c.HealthCheck.Disable && len(c.HealthCheck.Test) > 0 && c.HealthCheck.Test[0] != "NONE" {
		if !hasHealthCheck(c.HealthCheck) || !slices.Contains([]string{"CMD", "CMD-SHELL"}, c.HealthCheck.Test[0]) {
			return nil, errors.New("invalid healthcheck.test")
		}
	}
	policy, retries, limit := strings.Cut(c.Restart, ":")
	if !slices.Contains([]string{"", "no", "always", "unless-stopped", "on-failure"}, policy) {
		return nil, fmt.Errorf("unknown restart policy %q", policy)
	}
	if limit {
		if n, err := strconv.Atoi(retries); policy != "on-failure" || err != nil || n < 0 {
			return nil, errors.New("invalid restart limit")
		}
	}
	memory, cpus := int64(c.MemLimit), c.CPUS
	if c.Deploy != nil && c.Deploy.Resources.Limits != nil {
		limits := c.Deploy.Resources.Limits
		memory = cmp.Or(memory, int64(limits.MemoryBytes))
		cpus = cmp.Or(cpus, float32(limits.NanoCPUs))
	}
	if cpus < 0 || cpus > settings.MaxCPUs || float32(int(cpus)) != cpus {
		return nil, errors.New("cpus must be a whole number from 1 to 16")
	}
	if memory != 0 && (memory < settings.MinMemory<<20 || memory > settings.MaxMemory<<20) {
		return nil, errors.New("memory must be between 64 MiB and 64 GiB")
	}
	s := &servicePlan{config: c, memory: cmp.Or(int((memory+(1<<20)-1)>>20), 1024), cpus: cmp.Or(int(cpus), 1), lan: "default"}
	names := []string{c.Name, c.ContainerName, c.Hostname}
	for key, nw := range c.Networks {
		s.lan = key
		if nw != nil {
			if nw.Ipv4Address != "" || nw.Ipv6Address != "" || nw.MacAddress != "" {
				return nil, errors.New("static service addresses are unsupported")
			}
			names = append(names, nw.Aliases...)
		}
	}
	if network := p.Networks[s.lan]; network.External || network.Driver != "" && network.Driver != "bridge" || len(network.DriverOpts) > 0 || len(network.Ipam.Config) > 0 {
		return nil, errors.New("use a local network without custom IPAM")
	}
	for _, name := range names {
		if name != "" && !slices.Contains(s.names, name) {
			if strings.ContainsAny(name, " \r\n\t") {
				return nil, fmt.Errorf("invalid hostname %q", name)
			}
			s.names = append(s.names, name)
		}
	}
	var config settings.Config
	for _, port := range c.Ports {
		if port.Published == "" || port.Published == "0" {
			return nil, errors.New("set a host port, as in 8080:80")
		}
		if problem := config.Publish([]byte(forwardSpec(port))); problem != "" {
			return nil, errors.New(problem)
		}
	}
	s.forwards = config.Forwards[:config.ForwardCount]
	for _, v := range c.Volumes {
		if v.Type == "bind" {
			src := v.Source
			if !path.IsAbs(src) {
				if !fs.ValidPath(path.Clean(src)) {
					return nil, fmt.Errorf("bind %q escapes the project", src)
				}
				src = path.Join(p.WorkingDir, src)
			}
			src = path.Clean(src)
			if !settings.BindSource([]byte(src)) {
				return nil, fmt.Errorf("use a named volume or a path below /mnt for %q", src)
			}
			m := settings.Mount{Target: []byte(strings.TrimSuffix(v.Target, "/")), ReadOnly: v.ReadOnly, Bind: true}
			if problem := config.AddMount([]byte(src), m); problem != "" {
				return nil, errors.New(problem)
			}
			s.volumes = append(s.volumes, serviceVolume{src, m})
			continue
		}
		if v.Type != "volume" || v.Source == "" {
			return nil, fmt.Errorf("use a named volume for %q, such as data:/data", v.Target)
		}
		source, ok := p.Volumes[v.Source]
		if !ok {
			return nil, fmt.Errorf("missing volume %q", v.Source)
		}
		if source.Driver != "" && source.Driver != "local" || len(source.DriverOpts) > 0 || v.Volume != nil && v.Volume.Subpath != "" {
			return nil, errors.New("unsupported volume driver or subpath")
		}
		target := strings.TrimSuffix(v.Target, "/")
		m := settings.Mount{Target: []byte(target), ReadOnly: v.ReadOnly, NoCopy: v.Volume != nil && v.Volume.NoCopy}
		if !settings.VolumeName([]byte(source.Name)) || strings.ContainsAny(target, "\n\r\x00") {
			return nil, errors.New("invalid volume path")
		}
		if problem := config.AddMount([]byte(source.Name), m); problem != "" {
			return nil, fmt.Errorf("volume %q: %s", source.Name, problem)
		}
		s.volumes = append(s.volumes, serviceVolume{source.Name, m})
	}
	return s, nil
}
