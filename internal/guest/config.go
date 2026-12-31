// Package guest describes virtual machines. The kernel and the program that
// runs in it, the launcher, read the same text.
package guest

const (
	MaxDisks    = 4
	MaxForwards = 8
	MaxArgs     = 32
	MaxEnv      = 32
	MaxConfig   = 1024
	MinMemory   = 64
	MaxMemory   = 64 << 10
	MaxCPUs     = 16

	// VolumePath precedes a volume's name in a path of the launcher.
	VolumePath = "/dev/volume/"
	// ConfigVariable has the text in the launcher's environment.
	ConfigVariable = "CAPYBARA_VM"
	// Suffix marks a file of the shell's file system as a configuration.
	Suffix = ".vm"
)

// Config has slices of the text that it was parsed from. The zero values of
// Image and Kind stand for what the boot loader supplied.
type Config struct {
	Image, Kind   []byte
	Run           []byte // the image of a container, for Timmy
	Files         []byte // private WFS2 volume for a native application
	Writeback     bool   // buffer writes on eligible private native volumes
	Grow          bool   // that volume takes the free space of the disk at each start
	Args          [MaxArgs][]byte
	ArgCount      int
	Env           [MaxEnv][]byte
	EnvCount      int
	Memory        int // MiB
	CPUs          int
	Autostart     bool
	Restart       bool // after an error
	RestartAlways bool // also after a clean exit
	Console       bool // takes the local console at boot
	Hypervisor    bool // allow a trusted native VMM to run guest kernels
	Display       bool // allow a native program to have the screen, the keyboard and the mouse
	Disks         [MaxDisks][]byte
	Mounts        [MaxDisks]Mount // same index as Disks, empty for a whole guest disk
	DiskCount     int
	Forwards      [MaxForwards]Forward
	ForwardCount  int
	Network

	// Console options for an unsaved timmy run. Saved containers have
	// an interactive terminal and take their name from the file.
	Login                    Login
	Project                  Project
	Name                     []byte
	Detach, Interactive, TTY bool
}

// Parse reads words of the form key=value, separated by spaces or newlines.
// It returns a description of the first mistake, or nothing.
func (c *Config) Parse(text []byte) string { return c.parse(text, false) }

// ParseProject accepts the resource list of a Compose supervisor. Each
// arg=SERVICE is followed by its forwards, so the kernel can identify
// the owner even when several services listen on the same guest port.
func (c *Config) ParseProject(text []byte) string { return c.parse(text, true) }

func (c *Config) parse(text []byte, project bool) string {
	*c = Config{Memory: 256, CPUs: 1, Interactive: true, TTY: true}
	if len(text) > MaxConfig {
		return "configuration too long"
	}
	explicitWriteback := false
	for len(text) > 0 {
		n := 0
		for n < len(text) && text[n] > ' ' {
			n++
		}
		word := text[:n]
		text = text[min(n+1, len(text)):]
		if n == 0 {
			continue
		}
		split := 0
		for split < n && word[split] != '=' {
			split++
		}
		if split == n || split+1 == n {
			return "expected key=value"
		}
		value := word[split+1:]
		for _, ch := range value {
			if ch >= 127 {
				return "expected ASCII"
			}
		}
		if string(word[:split]) == "writeback" {
			explicitWriteback = true
		}
		before := c.ForwardCount
		if problem := c.set(word[:split], value); problem != "" {
			return problem
		}
		if project && c.ForwardCount > before {
			if c.ArgCount == 0 || c.ArgCount > MaxServices {
				return "a Compose port needs a service"
			}
			c.Forwards[before].Service = byte(c.ArgCount)
		}
	}
	if !explicitWriteback {
		c.Writeback = c.Files != nil
	}
	return c.validate()
}

func option(flag *bool, value []byte, problem string) string {
	switch string(value) {
	case "on":
		*flag = true
	case "off":
		*flag = false
	default:
		return problem
	}
	return ""
}

func (c *Config) set(key, value []byte) string {
	switch string(key) {
	case "image":
		if !VolumeName(value) {
			return "image must name a volume"
		}
		c.Image = value
	case "files":
		if c.Files != nil || len(value) > 32 || string(value) == "." || string(value) == ".." || WholeDisk(value) != 0 {
			return "files must name one volume"
		}
		if !nameOK(value, 32) {
			return "files must name a volume on the main disk"
		}
		c.Files = value
	case "writeback":
		return option(&c.Writeback, value, "writeback must be on or off")
	case "grow":
		return option(&c.Grow, value, "grow must be on or off")
	case "arg":
		if c.ArgCount == MaxArgs {
			return "too many arguments"
		}
		c.Args[c.ArgCount] = value
		c.ArgCount++
	case "env":
		if c.EnvCount == MaxEnv {
			return "too many environment variables"
		}
		eq := 0
		for eq < len(value) && value[eq] != '=' {
			ch := value[eq]
			if !(ch == '_' || ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || eq > 0 && ch >= '0' && ch <= '9') {
				return "env must be NAME=value"
			}
			eq++
		}
		if eq == 0 || eq == len(value) {
			return "env must be NAME=value"
		}
		key := value[:eq]
		if string(key) == ConfigVariable || string(key) == "CAPYBARA_NETWORK" {
			return "reserved environment variable"
		}
		if c.HasEnv(key) {
			return "environment variable is there twice"
		}
		c.Env[c.EnvCount] = value
		c.EnvCount++
	case "guest":
		if string(value) != "mola" && string(value) != "timmy" && string(value) != "native" {
			return "guest must be mola, timmy or native"
		}
		c.Kind = value
	case "run":
		if c.Run != nil {
			return "run is there twice"
		}
		c.Run = value
	case "memory":
		var ok bool
		if c.Memory, ok = number(value, MinMemory, MaxMemory); !ok {
			return "memory must be 64 to 65536 MiB"
		}
	case "cpus":
		var ok bool
		if c.CPUs, ok = number(value, 1, MaxCPUs); !ok {
			return "cpus must be 1 to 16"
		}
	case "autostart":
		return option(&c.Autostart, value, "autostart must be on or off")
	case "restart":
		c.RestartAlways = string(value) == "always"
		if c.RestartAlways {
			c.Restart = true
			return ""
		}
		return option(&c.Restart, value, "restart must be on, off or always")
	case "console":
		return option(&c.Console, value, "console must be on or off")
	case "hypervisor":
		return option(&c.Hypervisor, value, "hypervisor must be on or off")
	case "display":
		return option(&c.Display, value, "display must be on or off")
	case "disk":
		if WholeDisk(value) == 0 && USBRoute(value) == nil && !VolumeName(value) {
			return "disk must name a volume or whole device"
		}
		return c.addDisk(value, Mount{})
	case "mount":
		return c.volume(value)
	case "forward":
		return c.Publish(value)
	case "network":
		if string(value) != "own" && string(value) != "shared" {
			return "network must be own or shared"
		}
		c.Own = string(value) == "own"
	case "address":
		if !c.Network.parse(value) {
			return "address must be IP/BITS or IP/BITS,GATEWAY, as in 192.168.1.50/24,192.168.1.1"
		}
	default:
		return "unknown key, expected image, guest, run, files, grow, writeback, arg, env, memory, cpus, disk, mount, forward, network, address, autostart, restart, console, display or hypervisor"
	}
	return ""
}

func (c *Config) validate() string {
	if c.Writeback && c.Files == nil {
		return "writeback needs files"
	}
	if c.Grow && c.Files == nil {
		return "grow needs files"
	}
	if c.Files != nil && c.HasDisk(c.Files) {
		return "a volume cannot be both files and disk"
	}
	if c.Run != nil && c.Kind != nil && string(c.Kind) != "timmy" {
		return "run requires guest=timmy"
	}
	if c.Files != nil && string(c.Kind) != "native" {
		return "files requires guest=native"
	}
	if c.Hypervisor && string(c.Kind) != "native" {
		return "hypervisor requires guest=native"
	}
	if c.Display && string(c.Kind) != "native" {
		return "display requires guest=native"
	}
	if (c.ArgCount != 0 || c.EnvCount != 0) && c.Run == nil && string(c.Kind) != "native" {
		return "arg and env require run or guest=native"
	}
	if !c.Own {
		for _, f := range c.Forwards[:c.ForwardCount] {
			if !f.UDP && f.Host == 22 {
				return "host TCP port 22 is reserved for SSH"
			}
		}
	}
	timmy := c.Run != nil || string(c.Kind) == "timmy"
	disks := 0
	for _, m := range c.Mounts[:c.DiskCount] {
		if m.Target == nil {
			disks++
		} else if !timmy {
			return "mount requires Timmy"
		}
	}
	if timmy && disks > 1 {
		return "Timmy takes one disk for the container, use mount for named volumes"
	}
	if timmy && c.Run == nil && disks == 0 {
		return "Timmy needs run=IMAGE or a disk with a saved container"
	}
	return ""
}

func (c *Config) HasEnv(key []byte) bool {
	for _, e := range c.Env[:c.EnvCount] {
		if len(e) > len(key) && e[len(key)] == '=' && string(e[:len(key)]) == string(key) {
			return true
		}
	}
	return false
}

// WholeDisk returns a number for the name of a disk, or zero. The USB disks usb,
// usb2 and so on have those from 1 on, the SATA disks sata, sata2 and so on
// those from 11 on, and the SCSI disks of a virtual machine those from 21 on.
func WholeDisk(name []byte) int {
	number := 1
	if n := len(name) - 1; n > 0 && name[n] >= '2' && name[n] <= '9' {
		name, number = name[:n], int(name[n]-'0')
	}
	switch string(name) {
	case "usb":
		return number
	case "sata":
		return 10 + number
	case "scsi":
		return 20 + number
	}
	return 0
}

func (c *Config) addDisk(name []byte, m Mount) string {
	if c.DiskCount == MaxDisks {
		return "too many disks"
	}
	if c.HasDisk(name) {
		return "disk is there twice"
	}
	c.Disks[c.DiskCount] = name
	c.Mounts[c.DiskCount] = m
	c.DiskCount++
	return ""
}

func (c *Config) HasDisk(name []byte) bool {
	for _, disk := range c.Disks[:c.DiskCount] {
		if string(disk) == string(name) {
			return true
		}
	}
	return false
}

func number(b []byte, low, high int) (int, bool) {
	n := 0
	if len(b) == 0 || len(b) > 6 {
		return 0, false
	}
	for _, ch := range b {
		if ch < '0' || ch > '9' {
			return 0, false
		}
		n = n*10 + int(ch-'0')
	}
	return n, n >= low && n <= high
}
