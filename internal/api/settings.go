package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
)

// Settings are the words of a file NAME.vm, see internal/guest.
type Settings struct {
	Image     string   `json:"image"` // a volume, or empty for the guest that came with the machine
	Guest     string   `json:"guest"`
	Run       string   `json:"run,omitempty"` // the image of a container
	Files     string   `json:"files,omitempty"`
	Args      []string `json:"args,omitempty"`
	Env       []string `json:"env,omitempty"`
	Memory    int      `json:"memory"` // MiB
	CPUs      int      `json:"cpus"`
	Disks     []string `json:"disks"`
	Mounts    []string `json:"mounts,omitempty"` // NAME:/path[:ro] inside a container
	Ports     []Port   `json:"ports"`
	Network   string   `json:"network"` // shared or own
	Address   string   `json:"address"` // a fixed one of its own
	Autostart bool     `json:"autostart"`
	Restart   bool     `json:"restart"`
	Other     []string `json:"other,omitempty"` // words that the form does not know
}

// Port is one of Capybara's that leads to one of the guest's.
type Port struct {
	Service  string `json:"service,omitempty"`
	Host     int    `json:"host"`
	Guest    int    `json:"guest"`
	IP       string `json:"ip,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}

// readSettings also takes a text with mistakes, for somebody to correct it.
func readSettings(text string) Settings {
	s := Settings{Memory: 256, CPUs: 1, Network: "shared", Disks: []string{}, Ports: []Port{}}
	for _, word := range strings.Fields(text) {
		key, value, _ := strings.Cut(word, "=")
		n, err := strconv.Atoi(value)
		switch {
		case key == "image":
			s.Image = value
		case key == "guest":
			s.Guest = value
		case key == "run":
			s.Run = value
		case key == "files":
			s.Files = value
		case key == "arg":
			s.Args = append(s.Args, value)
		case key == "env":
			s.Env = append(s.Env, value)
		case key == "memory" && err == nil:
			s.Memory = n
		case key == "cpus" && err == nil:
			s.CPUs = n
		case key == "disk":
			s.Disks = append(s.Disks, value)
		case key == "mount":
			s.Mounts = append(s.Mounts, value)
		case key == "forward":
			var p Port
			ports, proto, _ := strings.Cut(value, "/")
			p.Protocol = proto
			host, to, _ := strings.Cut(ports, ":")
			if from, dest, ok := strings.Cut(to, ":"); ok {
				p.IP, host, to = host, from, dest
			}
			p.Host, _ = strconv.Atoi(host)
			p.Guest, _ = strconv.Atoi(to)
			s.Ports = append(s.Ports, p)
		case key == "network":
			s.Network = value
		case key == "address":
			s.Network, s.Address = "own", value
		case key == "autostart":
			s.Autostart = value == "on"
		case key == "restart":
			s.Restart = value == "on"
		default:
			s.Other = append(s.Other, word)
		}
	}
	return s
}

// text returns what goes to the file, or the first mistake.
func (s *Settings) text() (string, error) {
	var words []string
	add := func(key, value string) {
		if value != "" {
			words = append(words, key+"="+value)
		}
	}
	add("image", s.Image)
	add("guest", s.Guest)
	add("run", s.Run)
	add("files", s.Files)
	for _, arg := range s.Args {
		add("arg", arg)
	}
	for _, env := range s.Env {
		add("env", env)
	}
	add("memory", strconv.Itoa(s.Memory))
	add("cpus", strconv.Itoa(s.CPUs))
	for _, disk := range s.Disks {
		add("disk", disk)
	}
	for _, mount := range s.Mounts {
		add("mount", mount)
	}
	for _, p := range s.Ports {
		if p.Host == servicePort && p.Protocol != "udp" && s.Network != "own" {
			return "", refuse(http.StatusBadRequest, "Port %d is reserved for the management API. Choose another for the guest.", servicePort)
		}
		value := fmt.Sprintf("%d:%d", p.Host, p.Guest)
		if p.IP != "" {
			value = p.IP + ":" + value
		}
		if p.Protocol != "" {
			value += "/" + p.Protocol
		}
		add("forward", value)
	}
	switch {
	case s.Network == "own" && s.Address != "":
		add("address", s.Address)
	case s.Network != "shared":
		add("network", s.Network)
	}
	if s.Autostart {
		add("autostart", "on")
	}
	if s.Restart {
		add("restart", "on")
	}
	words = append(words, s.Other...)
	text := strings.Join(words, " ")
	for _, word := range words {
		for _, ch := range []byte(word) {
			if ch <= ' ' || ch >= 127 {
				return "", refuse(http.StatusBadRequest, "%q has a space, or a character that the settings cannot have.", word)
			}
		}
	}
	var c guest.Config
	if mistake := c.Parse([]byte(text)); mistake != "" {
		return "", refuse(http.StatusBadRequest, "The settings are not valid: %s.", mistake)
	}
	return text, nil
}

// validName checks the name of a guest or volume.
func validName(name string, most int) error {
	good := name != "" && len(name) <= most && name != "." && name != ".."
	for _, ch := range []byte(name) {
		good = good && (ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '-' || ch == '_')
	}
	if !good {
		return refuse(http.StatusBadRequest, "A name has 1 to %d letters, digits, dots, dashes or underscores, and no spaces.", most)
	}
	return nil
}

// validGuest also refuses names that the shell takes for something else.
func validGuest(name string) error {
	if err := validName(name, fs.MaxName-len(guest.Suffix)); err != nil {
		return err
	}
	if _, err := strconv.Atoi(name); err == nil {
		return refuse(http.StatusBadRequest, "The name of a guest cannot be a number.")
	}
	if name == "api" {
		return refuse(http.StatusBadRequest, "The management service has the name api. Choose another one.")
	}
	return nil
}

// splitVolume returns the disk of a volume, which is empty for the main one.
func splitVolume(name string) (disk, volume string) {
	key, vol := guest.SplitVolume([]byte(name))
	return string(key), string(vol)
}

func validVolume(name string) error {
	if guest.WholeDisk([]byte(name)) != 0 || guest.USBRoute([]byte(name)) != nil {
		return refuse(http.StatusBadRequest, "%s is a whole disk.", name)
	}
	_, volume := splitVolume(name)
	if volume == "" && (strings.Contains(name, ":") || strings.HasPrefix(name, "/")) {
		return refuse(http.StatusBadRequest, "Invalid volume path %q. Use /.volumes/VOLUME or /mnt/NAME/.volumes/VOLUME.", name)
	}
	return validName(volume, fs.MaxVolumeName)
}
