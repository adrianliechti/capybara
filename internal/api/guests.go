package api

import (
	"cmp"
	"io"
	"net/http"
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
// The management service itself is in the list too.
type Guest struct {
	Name     string           `json:"name"`
	State    string           `json:"state"` // running, waiting or off
	Service  bool             `json:"service,omitempty"`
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

func (s *Service) guests() ([]*Guest, error) {
	m, err := s.machine()
	if err != nil {
		return nil, err
	}
	var list []*Guest
	byName := func(name string) *Guest {
		i := slices.IndexFunc(list, func(g *Guest) bool { return g.Name == name })
		if i < 0 {
			i = len(list)
			list = append(list, &Guest{Name: name, State: off})
		}
		return list[i]
	}
	for _, p := range m.Processes {
		if p.Name == "" {
			continue // a command of the shell
		}
		g := byName(p.Name)
		if g.State == running { // two can have one name
			g = &Guest{Name: p.Name}
			list = append(list, g)
		}
		g.State, g.Service, g.ID, g.Log = running, p.Service, p.ID, p.Output != 0
		g.CPU, g.Uptime, g.Memory, g.CPUs = p.Ran, p.Uptime, p.Memory, p.CPUs
		g.Restarts, g.Last = p.Restarts, p.Last
		g.Services = p.Services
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
		text, err := s.settings(f)
		problem := ""
		if err != nil {
			problem = err.Error()
		} else {
			problem = new(guest.Config).Parse([]byte(text))
		}
		byName(f.Name)
		settings := readSettings(text)
		for _, g := range list {
			if g.Name == f.Name {
				g.Settings, g.Problem = &settings, problem
			}
		}
	}
	// The boot image advertises launchers on /v1/machine. They only
	// become guests when started or when somebody saves a configuration.
	for _, g := range list {
		g.Bundled = g.Settings == nil && slices.Contains(m.Bundled, g.Name)
		g.Log = g.Log || slices.Contains(m.Logs, g.Name)
	}
	slices.SortStableFunc(list, func(a, b *Guest) int { return cmp.Compare(a.Name, b.Name) })
	return list, nil
}

func (s *Service) guest(name string) (*Guest, error) {
	list, err := s.guests()
	if err != nil {
		return nil, err
	}
	for _, g := range list {
		if g.Name == name && !g.Service {
			return g, nil
		}
	}
	return nil, refuse(http.StatusNotFound, "There is no guest %s.", name)
}

func (s *Service) listGuests(w http.ResponseWriter, r *http.Request) error {
	list, err := s.guests()
	if err != nil {
		return err
	}
	return reply(w, list)
}

// newDisk is a volume for a new guest: an empty one with a size, or a clone.
type newDisk struct {
	Name string `json:"name"`
	Size int    `json:"size_mib"`
	From string `json:"from"`
}

func (d *newDisk) make(s *Service) error {
	if err := validVolume(d.Name); err != nil {
		return err
	}
	if d.From != "" {
		if err := validVolume(d.From); err != nil {
			return err
		}
		disk, _ := splitVolume(d.From)
		if other, _ := splitVolume(d.Name); other != disk {
			// A label and a UUID can describe the same filesystem. The
			// kernel checks the actual stores again at clone time.
			state, err := s.volumes()
			if err != nil {
				return err
			}
			same := false
			for i := range state.Disks {
				v := &state.Disks[i]
				if v.selectedBy(disk) && v.selectedBy(other) {
					same = true
					break
				}
			}
			if !same {
				return refuse(http.StatusBadRequest, "A clone has to be on the same disk as %s.", d.From)
			}
		}
		return s.do("volume clone %s %s", d.From, d.Name)
	}
	if d.Size < 1 || d.Size > 524288 {
		return refuse(http.StatusBadRequest, "A volume has 1 MiB to 512 GiB.")
	}
	return s.do("volume create %s %d", d.Name, d.Size)
}

// createGuest does all that a new guest needs. If one step fails, nothing
// stays, except that a guest that does not start is still there.
func (s *Service) createGuest(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name     string   `json:"name"`
		Settings Settings `json:"settings"`
		Disk     *newDisk `json:"new_disk"`
		Start    bool     `json:"start"`
	}
	if err := take(w, r, &in); err != nil {
		return err
	}
	if err := validGuest(in.Name); err != nil {
		return err
	}
	if g, err := s.guest(in.Name); err == nil && (g.Settings != nil || g.State != off) {
		return refuse(http.StatusConflict, "There already is a guest %s.", in.Name)
	}
	if in.Disk != nil {
		in.Settings.Disks = append([]string{in.Disk.Name}, in.Settings.Disks...)
	}
	line, err := writeSettings(in.Name, &in.Settings)
	if err != nil {
		return err
	}
	if in.Disk != nil {
		if err := in.Disk.make(s); err != nil {
			return refuse(http.StatusConflict, "The volume %s: %s", in.Disk.Name, err)
		}
	}
	if err := s.do("%s", line); err != nil {
		if in.Disk != nil {
			s.do("volume rm %s", in.Disk.Name)
		}
		return err
	}
	out := struct {
		Problem string `json:"problem,omitempty"`
	}{}
	if in.Start {
		if err := s.start(in.Name); err != nil {
			out.Problem = err.Error()
		}
	}
	return reply(w, out)
}

func (s *Service) start(name string) error {
	defer s.changed()
	out, err := s.sys.Run("start " + name)
	if err == nil && !strings.HasPrefix(out, "Started process ") {
		err = refuse(http.StatusConflict, "%s", plain(strings.TrimSpace(out)))
	}
	return err
}

func writeSettings(name string, settings *Settings) (string, error) {
	text, err := settings.text()
	if err != nil {
		return "", err
	}
	line := "write " + name + guest.Suffix + " " + text
	if len(line) > 1024 {
		return "", refuse(http.StatusBadRequest, "The settings are too long. Use shorter names.")
	}
	return line, nil
}

func (s *Service) changeGuest(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if err := validGuest(name); err != nil {
		return err
	}
	if _, err := s.guest(name); err != nil {
		return err
	}
	var in Settings
	if err := take(w, r, &in); err != nil {
		return err
	}
	line, err := writeSettings(name, &in)
	if err != nil {
		return err
	}
	return s.do("%s", line)
}

func (s *Service) removeGuest(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if err := validGuest(name); err != nil {
		return err
	}
	g, err := s.guest(name)
	if err != nil {
		return err
	}
	if g.State != off {
		return refuse(http.StatusConflict, "%s still runs. Stop it first.", name)
	}
	if g.Settings == nil {
		return refuse(http.StatusConflict, "%s came with the machine and has no settings to delete.", name)
	}
	return s.do("rm %s%s", name, guest.Suffix)
}

// guestLog returns the last output, also of a guest that ended.
func (s *Service) guestLog(w http.ResponseWriter, r *http.Request) error {
	g, err := s.guest(r.PathValue("name"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if !g.Log {
		return nil
	}
	out, err := s.sys.Run("log " + g.Name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, strings.TrimSuffix(out, "\n"))
	return err
}
