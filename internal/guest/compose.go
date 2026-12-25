package guest

const MaxServices = 8
const maxProjectName = 36 // leave room for compose- and .vm in a host filename

// Project describes how to find a Compose file and the process supervising
// its services. YAML and interpolation are handled by the bundled launcher.
type Project struct {
	File, Name, Action []byte
	Options            [8]ProjectOption // additional files and profiles, in order
	OptionCount        int
	Exec               []byte // original arguments, including quotes
	ExitFrom, List     []byte
	Detached, Quiet    bool
	Services           [MaxServices][]byte
	Count              int
	Port               uint16
	UDP                bool
}

type ProjectOption struct {
	Flag  string
	Value []byte
}

const ComposeUsage = "timmy compose [-f FILE...] [--env-file FILE] [--profile NAME] [-p PROJECT] up [-d | --exit-code-from SERVICE] [SERVICE...] | run | config [-q | --services | --images | --profiles | --volumes] | ps [SERVICE...] | logs [SERVICE...] | port [--protocol tcp|udp] SERVICE PORT | exec [-it|-T] SERVICE COMMAND | down"

func (p *Project) Parse(args []byte) string {
	*p = Project{}
	protocol := false
	for len(args) > 0 {
		word, left := cut(args, ' ')
		args = left
		if len(word) == 0 {
			continue
		}
		flag, value := cut(word, '=')
		switch string(flag) {
		case "-f", "--file", "--env-file", "--profile", "-p", "--project-name", "--protocol", "--exit-code-from":
			if value == nil {
				for len(args) > 0 && args[0] == ' ' {
					args = args[1:]
				}
				value, args = cut(args, ' ')
			}
			if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
				value = value[1 : len(value)-1]
			}
			if len(value) == 0 {
				return ComposeUsage
			}
			if string(flag) == "--exit-code-from" {
				if p.ExitFrom != nil || !nameOK(value, 48) || value[0] == '-' {
					return ComposeUsage
				}
				p.ExitFrom = value
			} else if string(flag) == "--protocol" {
				if protocol || string(value) != "tcp" && string(value) != "udp" {
					return ComposeUsage
				}
				protocol, p.UDP = true, string(value) == "udp"
			} else if (string(flag) == "-f" || string(flag) == "--file") && p.File == nil {
				p.File = value
			} else if string(flag) == "-p" || string(flag) == "--project-name" {
				if p.Name != nil || !projectName(value) {
					return "invalid Compose project name"
				}
				p.Name = value
			} else {
				if p.OptionCount == len(p.Options) {
					return "too many Compose files and profiles"
				}
				key := "-f"
				switch string(flag) {
				case "--env-file":
					key = "--env-file"
				case "--profile":
					if string(value) != "*" && (!nameOK(value, 48) || value[0] == '.' || value[0] == '-' || value[0] == '_') {
						return "invalid Compose profile"
					}
					key = "--profile"
				}
				p.Options[p.OptionCount] = ProjectOption{key, value}
				p.OptionCount++
			}
			continue
		}
		switch string(word) {
		case "-d", "--detach":
			p.Detached = true
		case "-q", "--quiet":
			p.Quiet = true
		case "--services", "--images", "--profiles", "--volumes":
			if p.List != nil {
				return ComposeUsage
			}
			p.List = word
		default:
			if word[0] == '-' {
				return ComposeUsage
			}
			if p.Action == nil {
				p.Action = word
				if string(word) == "exec" {
					if protocol || p.Detached || p.Quiet || p.ExitFrom != nil || p.List != nil || len(args) == 0 {
						return ExecUsage
					}
					p.Exec = args
					return ""
				}
			} else {
				if !nameOK(word, 48) || p.Count == len(p.Services) {
					return "invalid service name or too many services"
				}
				p.Services[p.Count] = word
				p.Count++
			}
		}
	}
	if protocol && string(p.Action) != "port" ||
		p.ExitFrom != nil && (p.Detached || string(p.Action) != "up" && string(p.Action) != "run") ||
		p.List != nil && (p.Quiet || string(p.Action) != "config") {
		return ComposeUsage
	}
	switch string(p.Action) {
	case "up", "run":
		if p.Quiet {
			return ComposeUsage
		}
	case "config":
		if p.Detached {
			return ComposeUsage
		}
	case "port":
		if p.Detached || p.Quiet || p.Count != 2 {
			return ComposeUsage
		}
		port, ok := number(p.Services[1], 1, 65535)
		if !ok {
			return ComposeUsage
		}
		p.Port, p.Count = uint16(port), 1
	case "ps", "logs":
		if p.Detached || p.Quiet {
			return ComposeUsage
		}
	case "down", "stop":
		if p.Detached || p.Quiet || p.Count != 0 {
			return ComposeUsage
		}
	default:
		return ComposeUsage
	}
	return ""
}

// Selects reports whether a ps, port or logs command includes this service.
func (p *Project) Selects(name []byte) bool {
	for _, service := range p.Services[:p.Count] {
		if string(service) == string(name) {
			return true
		}
	}
	return p.Count == 0
}

func projectName(s []byte) bool {
	if len(s) == 0 || len(s) > maxProjectName || s[0] == '-' || s[0] == '_' {
		return false
	}
	for _, b := range s {
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

// Directory returns the parent as written on the command line. Only the
// root keeps its trailing slash. Relative names start on the main disk.
func (p *Project) Directory() []byte {
	for i := len(p.File) - 1; i >= 0; i-- {
		if p.File[i] == '/' {
			return p.File[:max(1, i)]
		}
	}
	return nil
}

// ID is stable even if the file changes or disappears before down.
// Zero means the directory needs an explicit name. Falling back to
// "default" here could select a different project's storage.
func (p *Project) ID(buf []byte) int {
	n := copy(buf, "compose-")
	if len(p.Name) != 0 {
		return n + copy(buf[n:], p.Name)
	}
	dir := p.Directory()
	if len(dir) == 0 || string(dir) == "/" {
		return n + copy(buf[n:], "default")
	}
	// A full UUID plus "_data" would exceed the block-volume name limit.
	// The kernel uses this spelling for both aliases of a disk root.
	if key, rest := SplitMount(dir); len(key) == len(ByUUID)+36 && len(rest) == 0 {
		n += copy(buf[n:], "disk-")
		return n + copy(buf[n:], key[len(ByUUID):len(ByUUID)+8])
	}
	for i := len(dir) - 1; i >= 0; i-- {
		if dir[i] == '/' {
			dir = dir[i+1:]
			break
		}
	}
	// Apply Compose's directory-name normalization for WFS2 names.
	// Explicit names are validated as written by Parse.
	var name [maxProjectName]byte
	count := 0
	for _, ch := range dir {
		if ch == '.' || count == 0 && (ch == '_' || ch == '-') {
			continue
		}
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		if count == len(name) {
			return 0
		}
		name[count] = ch
		count++
	}
	if !projectName(name[:count]) {
		return 0
	}
	return n + copy(buf[n:], name[:count])
}

const (
	ServiceWaiting = iota
	ServiceStarting
	ServiceRunning
	ServiceHealthy
	ServiceStopping
	ServiceUnhealthy
	ServiceExited
	ServiceFailed
)

func Stage(n byte) string {
	switch n {
	case ServiceStarting:
		return "starting"
	case ServiceRunning:
		return "running"
	case ServiceHealthy:
		return "healthy"
	case ServiceUnhealthy:
		return "unhealthy"
	case ServiceStopping:
		return "stopping"
	case ServiceExited:
		return "exited"
	case ServiceFailed:
		return "failed"
	}
	return "waiting"
}

// AllowsInput limits the launcher's read-only access during project setup.
// A project in / must not gain access to files on other mounts.
func (p *Project) AllowsInput(path []byte) bool {
	disk, file := SplitMount(path)
	if len(file) == 0 {
		return false
	}
	dir := p.Directory()
	if len(dir) != 0 && dir[0] == '/' {
		key, root := SplitMount(dir)
		if string(key) != string(disk) {
			return false
		}
		dir = root
	} else if string(disk) != "/" {
		return false
	}
	return len(dir) == 0 || len(file) > len(dir)+1 && string(file[:len(dir)]) == string(dir) && file[len(dir)] == '/'
}
