package guest

// Project describes how to find a Compose file and the process supervising
// its services. YAML and interpolation are handled by the bundled launcher.
const MaxServices = 8

type Project struct {
	File, Name, Action []byte
	Exec               []byte // original arguments, including quotes
	Detached, Quiet    bool
	Services           [MaxServices][]byte
	Count              int
}

const ComposeUsage = "timmy compose [-f FILE] [-p PROJECT] up [-d] [SERVICE...] | run | config [-q] | ps | logs | exec [-it|-T] SERVICE COMMAND | down"

func (p *Project) Parse(args []byte) string {
	*p = Project{}
	for len(args) > 0 {
		word, left := cut(args, ' ')
		args = left
		if len(word) == 0 {
			continue
		}
		flag, value := cut(word, '=')
		switch string(flag) {
		case "-f", "--file", "-p", "--project-name":
			if value == nil {
				for len(args) > 0 && args[0] == ' ' {
					args = args[1:]
				}
				value, args = cut(args, ' ')
			}
			if len(value) == 0 {
				return ComposeUsage
			}
			if string(flag) == "-f" || string(flag) == "--file" {
				if p.File != nil {
					return "only one Compose file is supported"
				}
				p.File = value
			} else {
				if p.Name != nil || !projectName(value) {
					return "invalid Compose project name"
				}
				p.Name = value
			}
			continue
		}
		switch string(word) {
		case "-d", "--detach":
			p.Detached = true
		case "-q", "--quiet":
			p.Quiet = true
		default:
			if word[0] == '-' {
				return ComposeUsage
			}
			if p.Action == nil {
				p.Action = word
				if string(word) == "exec" {
					if p.Detached || p.Quiet || len(args) == 0 {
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
	switch string(p.Action) {
	case "up", "run":
		if p.Quiet {
			return ComposeUsage
		}
	case "config":
		if p.Detached {
			return ComposeUsage
		}
	case "ps", "logs", "down", "stop":
		if p.Detached || p.Quiet || p.Count != 0 {
			return ComposeUsage
		}
	default:
		return ComposeUsage
	}
	return ""
}

func projectName(s []byte) bool {
	if len(s) == 0 || len(s) > 36 || s[0] == '-' || s[0] == '_' {
		return false
	}
	for _, b := range s {
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

// Directory returns the parent as written on the command line, without
// a trailing slash. Relative names start on the main disk.
func (p *Project) Directory() []byte {
	for i := len(p.File) - 1; i >= 0; i-- {
		if p.File[i] == '/' {
			return p.File[:i]
		}
	}
	return nil
}

// ID is stable even if the file changes or disappears before down.
func (p *Project) ID(buf []byte) int {
	n := copy(buf, "compose-")
	if len(p.Name) != 0 {
		return n + copy(buf[n:], p.Name)
	}
	dir := p.Directory()
	for i := len(dir) - 1; i >= 0; i-- {
		if dir[i] == '/' {
			dir = dir[i+1:]
			break
		}
	}
	if projectName(dir) && string(p.Directory()) != "/mnt/main" {
		return n + copy(buf[n:], dir)
	}
	return n + copy(buf[n:], "default")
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

// AllowsInput is also checked by the kernel for the launcher's read-only
// access during project setup. All file names are canonical under /mnt.
func (p *Project) AllowsInput(path []byte) bool {
	dir := p.Directory()
	if len(dir) == 0 || dir[0] != '/' {
		const root = "/mnt/main/"
		if len(path) < len(root) || string(path[:len(root)]) != root {
			return false
		}
		path = path[len(root):]
	}
	if len(dir) > 0 {
		if len(path) <= len(dir) || string(path[:len(dir)]) != string(dir) || path[len(dir)] != '/' {
			return false
		}
		path = path[len(dir)+1:]
	}
	return len(path) > 0
}
