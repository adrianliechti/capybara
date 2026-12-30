package status

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/adrianliechti/capybara/internal/guest"
)

// ComposeService is a service in a running Timmy project. Keep the
// supervisor's settings and registry credentials out of this summary.
type ComposeService struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// Guest is one that runs, that is to start again or that has a file NAME.vm.
type Guest struct {
	Name     string           `json:"name"`
	Kind     string           `json:"kind,omitempty"`    // container, compose, vm or process
	Program  string           `json:"program,omitempty"` // what it runs, such as nginx or Debian
	State    string           `json:"state"`             // running, waiting or off
	Bundled  bool             `json:"bundled,omitempty"` // it came with the machine and needs no file
	ID       int              `json:"id,omitempty"`
	CPU      uint64           `json:"cpu_ms"`
	Uptime   uint64           `json:"uptime_s"`
	Memory   uint64           `json:"memory_bytes"`
	CPUs     int              `json:"cpus"`              // of the machine, which it has now
	Address  string           `json:"address,omitempty"` // of its own
	Own      bool             `json:"own_address"`
	Conflict bool             `json:"address_in_use,omitempty"` // by somebody else
	Restarts uint64           `json:"restarts"`
	Last     string           `json:"last_end,omitempty"` // why it started again, or will
	StartsIn uint64           `json:"starts_in_s,omitempty"`
	Log      bool             `json:"log"` // there is output to show
	Ports    []Port           `json:"ports,omitempty"`
	Services []ComposeService `json:"services,omitempty"`
	Settings *Settings        `json:"settings,omitempty"`
	Problem  string           `json:"problem,omitempty"` // with the settings
}

const (
	running = "running"
	pausing = "waiting"
	off     = "off"
)

func (s Source) guests(m *machineState) []*Guest {
	list := []*Guest{}
	byName := func(name string) *Guest {
		i := slices.IndexFunc(list, func(g *Guest) bool { return g.Name == name })
		if i < 0 {
			i = len(list)
			list = append(list, &Guest{Name: name, State: off})
		}
		return list[i]
	}
	for _, p := range m.Processes {
		if p.Name == "" || p.Service {
			continue // a command of the shell
		}
		g := byName(p.Name)
		if g.State == running { // two can have one name
			g = &Guest{Name: p.Name}
			list = append(list, g)
		}
		g.State, g.ID, g.Log = running, p.ID, p.Output != 0
		g.CPU, g.Uptime, g.Memory, g.CPUs = p.Ran, p.Uptime, p.Memory, p.CPUs
		g.Restarts, g.Last = p.Restarts, p.Last
		g.Services = p.Services
		g.Kind, g.Program = kindOf(p.Guest, p.Run, p.Image, p.Hypervisor)
		for _, f := range p.Ports {
			protocol := "tcp"
			if f.UDP {
				protocol = "udp"
			}
			g.Ports = append(g.Ports, Port{Service: f.Service, Host: f.Host, Guest: f.Guest, IP: f.IP.String(), Protocol: protocol})
		}
		if p.Network != nil {
			g.Own, g.Address, g.Conflict = true, address(p.Network.Address).String(), p.Network.Conflict
		}
	}
	for _, p := range m.Waiting {
		g := byName(p.Name)
		if g.State == off {
			g.State, g.StartsIn = pausing, p.In
			g.Restarts, g.Last = p.Restarts, p.Last
		}
	}
	for _, f := range m.Files {
		text, err := s.Files.ReadFile("/"+f.Name+guest.Suffix, guest.MaxConfig)
		var c guest.Config
		problem := c.Parse(text)
		if err != nil {
			problem = err.Error()
		}
		byName(f.Name)
		settings := describe(&c)
		for _, g := range list {
			if g.Name == f.Name {
				g.Settings, g.Problem = &settings, problem
				if g.State != running {
					g.Kind, g.Program = kindOf(string(c.Kind), string(c.Run), string(c.Image), c.Hypervisor)
				}
			}
		}
	}
	// The boot image lists its launchers separately. They only
	// become guests when started or when somebody saves a configuration.
	for _, g := range list {
		g.Bundled = g.Settings == nil && slices.Contains(m.Bundled, g.Name)
		g.Log = g.Log || slices.Contains(m.Logs, g.Name)
	}
	slices.SortStableFunc(list, func(a, b *Guest) int { return cmp.Compare(a.Name, b.Name) })
	return list
}

// kindOf says in the user's words what a configuration describes.
func kindOf(kind, run, image string, hypervisor bool) (string, string) {
	switch {
	case kind == "native" && hypervisor:
		return "vm", image // it brings its own VMM
	case kind == "native":
		return "process", image
	case kind != "mola" && run == "compose":
		return "compose", ""
	case kind == "timmy" || run != "":
		return "container", run
	case image != "":
		return "vm", image
	}
	return "vm", "Debian"
}

// Settings are the words of a file NAME.vm, see internal/guest.
type Settings struct {
	Image         string   `json:"image"` // a volume, or empty for the guest that came with the machine
	Guest         string   `json:"guest"`
	Run           string   `json:"run,omitempty"` // the image of a container
	Files         string   `json:"files,omitempty"`
	Grow          bool     `json:"grow,omitempty"`
	Memory        int      `json:"memory"` // MiB
	CPUs          int      `json:"cpus"`
	Disks         []string `json:"disks"`
	Ports         []Port   `json:"ports"`
	Autostart     bool     `json:"autostart"`
	Restart       bool     `json:"restart"`
	RestartAlways bool     `json:"restart_always,omitempty"`
	Console       bool     `json:"console,omitempty"`
}

// Port is one of Capybara's that leads to one of the guest's.
type Port struct {
	Service  string `json:"service,omitempty"`
	Host     int    `json:"host"`
	Guest    int    `json:"guest"`
	IP       string `json:"ip,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

// Use the same parser as the launcher. Routine inventory must not include
// command arguments or environment variables that may contain credentials.
func describe(c *guest.Config) Settings {
	v := Settings{Image: string(c.Image), Guest: string(c.Kind), Run: string(c.Run),
		Files: string(c.Files), Grow: c.Grow, Memory: c.Memory, CPUs: c.CPUs,
		Autostart: c.Autostart, Restart: c.Restart, RestartAlways: c.RestartAlways, Console: c.Console,
		Disks: []string{}, Ports: []Port{}}
	for i, name := range c.Disks[:c.DiskCount] {
		if !c.Mounts[i].Bind {
			v.Disks = append(v.Disks, string(name))
		}
	}
	for _, f := range c.Forwards[:c.ForwardCount] {
		protocol := "tcp"
		if f.UDP {
			protocol = "udp"
		}
		v.Ports = append(v.Ports, Port{Host: int(f.Host), Guest: int(f.Guest), IP: address(f.IP).String(), Protocol: protocol})
	}
	return v
}

func table(list []*Guest) string {
	var out strings.Builder
	fmt.Fprintf(&out, "%-20s %-9s %8s %12s  %s\n", "NAME", "STATE", "CPU", "MEMORY", "ADDRESS")
	for _, g := range list {
		line := fmt.Sprintf("%-20s %-9s %7.1fs %8d MiB  %s", g.Name, g.State, float64(g.CPU)/1000, g.Memory>>20, g.Address)
		switch g.State {
		case off:
			line = fmt.Sprintf("%-20s %s", g.Name, g.State)
		case pausing:
			line = fmt.Sprintf("%-20s %s (%d s)", g.Name, g.State, g.StartsIn)
		}
		fmt.Fprintln(&out, strings.TrimRight(line, " "))
		if g.Problem != "" {
			fmt.Fprintf(&out, "  %s.vm: %s\n", g.Name, g.Problem)
		}
		for _, service := range g.Services {
			fmt.Fprintf(&out, "  %-18s %s\n", service.Name, service.State)
		}
	}
	return out.String()
}
