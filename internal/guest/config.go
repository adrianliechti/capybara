// Package guest describes virtual machines. The kernel and the program that
// runs in it, the launcher, read the same text.
package guest

const (
	MaxDisks    = 4
	MaxForwards = 8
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

// Forward is a TCP port of Capybara that leads to one of the guest.
type Forward struct{ Host, Guest uint16 }

// Config has slices of the text that it was parsed from. The zero values of
// Image and Kind stand for what the boot loader supplied.
type Config struct {
	Image, Kind  []byte
	Memory       int // MiB
	CPUs         int
	Autostart    bool
	Restart      bool // after an error
	Disks        [MaxDisks][]byte
	DiskCount    int
	Forwards     [MaxForwards]Forward
	ForwardCount int
	Network
}

// Parse reads words of the form key=value, separated by spaces or newlines.
// It returns a description of the first mistake, or nothing.
func (c *Config) Parse(text []byte) string {
	*c = Config{Memory: 256, CPUs: 1}
	if len(text) > MaxConfig {
		return "configuration too long"
	}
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
		switch string(word[:split]) {
		case "image":
			c.Image = value
		case "guest":
			if string(value) != "roomette" && string(value) != "debian" {
				return "guest must be roomette or debian"
			}
			c.Kind = value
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
			if string(value) != "on" && string(value) != "off" {
				return "autostart must be on or off"
			}
			c.Autostart = len(value) == 2
		case "restart":
			if string(value) != "on" && string(value) != "off" {
				return "restart must be on or off"
			}
			c.Restart = len(value) == 2
		case "disk":
			if c.DiskCount == MaxDisks {
				return "too many disks"
			}
			if c.HasDisk(value) {
				return "disk is there twice"
			}
			c.Disks[c.DiskCount] = value
			c.DiskCount++
		case "forward":
			if c.ForwardCount == MaxForwards {
				return "too many forwards"
			}
			colon := 0
			for colon < len(value) && value[colon] != ':' {
				colon++
			}
			if colon == len(value) {
				return "forward must be HOST:GUEST"
			}
			host, ok1 := number(value[:colon], 1, 65535)
			to, ok2 := number(value[colon+1:], 1, 65535)
			if !ok1 || !ok2 {
				return "forward must be HOST:GUEST"
			}
			c.Forwards[c.ForwardCount] = Forward{uint16(host), uint16(to)}
			c.ForwardCount++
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
			return "unknown key, expected image, guest, memory, cpus, disk, forward, network, address, autostart or restart"
		}
	}
	return ""
}

// WholeDisk returns a number for the name of a disk, or zero. The USB disks usb,
// usb2 and so on have those from 1 on, and the SATA disks sata, sata2 and so on
// those from 11 on.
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
	}
	return 0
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
