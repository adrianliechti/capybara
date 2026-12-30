package guest

// Mount binds a named volume at Target inside a container. The kernel gives
// the launcher access to just its disks, never a path in the host filesystem.
type Mount struct {
	Target                 []byte
	ReadOnly, NoCopy, Bind bool
}

func nameOK(name []byte, max int) bool {
	if len(name) == 0 || len(name) > max || string(name) == "." || string(name) == ".." {
		return false
	}
	for _, ch := range name {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '.' || ch == '-' || ch == '_') {
			return false
		}
	}
	return true
}

// InstanceName is shared by one-off containers and saved guest files.
// Numeric names are ambiguous with a process ID on the console.
func InstanceName(name []byte) bool {
	if !nameOK(name, 45) || string(name) == "sshd" || string(name) == "moled" {
		return false
	}
	for _, c := range name {
		if c < '0' || c > '9' {
			return true
		}
	}
	return false
}

func cut(text []byte, ch byte) ([]byte, []byte) {
	for i, b := range text {
		if b == ch {
			return text[:i], text[i+1:]
		}
	}
	return text, nil
}

const mountUsage = "a mount needs a named volume or host path and an absolute target, as in data:/app"

// volume accepts NAME:/path, optionally followed by a mode.
func (c *Config) volume(value []byte) string {
	i := 0
	for i+1 < len(value) && !(value[i] == ':' && value[i+1] == '/') {
		i++
	}
	if i+1 >= len(value) {
		return mountUsage
	}
	var m Mount
	var opts []byte
	m.Target, opts = cut(value[i+1:], ':')
	mode := false
	for opts != nil {
		var opt []byte
		opt, opts = cut(opts, ',')
		switch string(opt) {
		case "ro", "rw":
			if mode {
				return "volume mode is there twice"
			}
			m.ReadOnly, mode = string(opt) == "ro", true
		case "nocopy":
			m.NoCopy = true
		default:
			return "volume options are ro, rw and nocopy"
		}
	}
	return c.AddMount(value[:i], m)
}

// longMount is the explicit --mount type=volume,src=NAME,dst=/path form.
func (c *Config) longMount(value []byte) string {
	var name, kind []byte
	var m Mount
	for value != nil {
		var part []byte
		part, value = cut(value, ',')
		key, v := cut(part, '=')
		switch string(key) {
		case "type":
			if kind != nil || string(v) != "volume" && string(v) != "bind" {
				return mountUsage
			}
			kind = v
		case "source", "src":
			if name != nil || len(v) == 0 {
				return mountUsage
			}
			name = v
		case "target", "dst", "destination":
			if m.Target != nil || len(v) == 0 {
				return mountUsage
			}
			m.Target = v
		case "readonly", "ro", "volume-nocopy":
			if v != nil {
				return "mount flags take no value"
			}
			if string(key) == "volume-nocopy" {
				m.NoCopy = true
			} else {
				m.ReadOnly = true
			}
		default:
			return "expected --mount type=volume,src=NAME,dst=/path"
		}
	}
	if (string(kind) == "bind") != BindSource(name) {
		return mountUsage
	}
	return c.AddMount(name, m)
}

// AddMount validates the same directory rules for run and Compose.
func (c *Config) AddMount(name []byte, m Mount) string {
	m.Bind = BindSource(name)
	if (!m.Bind && !VolumeName(name)) || m.Bind && m.NoCopy || len(m.Target) == 0 || m.Target[0] != '/' {
		return mountUsage
	}
	for part := m.Target[1:]; part != nil; {
		var dir []byte
		dir, part = cut(part, '/')
		if len(dir) == 0 || string(dir) == "." || string(dir) == ".." {
			return "a mount needs a directory below / without empty, . or .. components"
		}
	}
	for _, old := range c.Mounts[:c.DiskCount] {
		if string(old.Target) == string(m.Target) {
			return "mount point is there twice"
		}
	}
	return c.addDisk(name, m)
}

// next removes quotes in place. There is no expansion or command substitution.
func next(line []byte) (word, rest []byte, problem string) {
	for len(line) > 0 && line[0] <= ' ' {
		line = line[1:]
	}
	if len(line) == 0 {
		return
	}
	var quote byte
	word = line[:0]
	for len(line) > 0 {
		b := line[0]
		line = line[1:]
		switch {
		case quote == 0 && b <= ' ':
			return word, line, ""
		case b == quote:
			quote = 0
		case quote == 0 && (b == '\'' || b == '"'):
			quote = b
		case b == '\\' && quote != '\'':
			if len(line) == 0 {
				return nil, nil, "unfinished escape"
			}
			word = word[:len(word)+1]
			word[len(word)-1], line = line[0], line[1:]
		default:
			word = word[:len(word)+1]
			word[len(word)-1] = b
		}
	}
	if quote != 0 {
		return nil, nil, "unclosed quote"
	}
	return word, nil, ""
}

// ParseLaunch accepts saved settings or a one-shot run from the console.
// The latter starts with "run " and has no key=value prefix.
func (c *Config) ParseLaunch(text []byte) string {
	action, args := cut(text, ' ')
	if string(action) == "exec" {
		if len(args) == 0 || len(text) > MaxConfig {
			return ExecUsage
		}
		*c = Config{Memory: MinMemory, CPUs: 1, Project: Project{Action: action, Exec: args}}
		return ""
	}
	if string(action) == "login" || string(action) == "logout" {
		*c = Config{Memory: 128, CPUs: 1}
		return c.Login.Parse(action, args)
	}
	if len(text) >= 4 && string(text[:4]) == "run " {
		return c.ParseRun(text[4:])
	}
	if len(text) >= 8 && string(text[:8]) == "compose " {
		*c = Config{Memory: 256, CPUs: 4}
		if len(text) > MaxConfig {
			return "command too long"
		}
		if reason := c.Project.Parse(text[8:]); reason != "" {
			return reason
		}
		if c.Project.Exec != nil {
			c.Memory, c.CPUs = MinMemory, 1
		}
		c.Detach = c.Project.Detached
		return ""
	}
	return c.Parse(text)
}

// ParseRun reads the arguments following "timmy run" into the same settings
// as a .vm file. The caller supplies a writable copy, for removing quotes.
func (c *Config) ParseRun(args []byte) string {
	*c = Config{CPUs: 1, Memory: 1024}
	if len(args) > MaxConfig {
		return "command too long"
	}
	for _, ch := range args {
		if (ch < ' ' && ch != '\t') || ch >= 127 {
			return "expected ASCII"
		}
	}
	flags := true
	for {
		word, left, problem := next(args)
		if problem != "" {
			return problem
		}
		if word == nil {
			break
		}
		args = left
		if c.Run != nil {
			if problem := c.set([]byte("arg"), word); problem != "" {
				return problem
			}
			continue
		}
		if len(word) == 0 {
			return "timmy run needs an image"
		}
		if !flags || word[0] != '-' {
			c.Run = word
			continue
		}
		if string(word) == "--" {
			flags = false
			continue
		}
		if len(word) > 1 && word[1] != '-' && (word[1] == 'i' || word[1] == 't' || word[1] == 'd') {
			for _, ch := range word[1:] {
				switch ch {
				case 'i':
					c.Interactive = true
				case 't':
					c.TTY = true
				case 'd':
					c.Detach = true
				default:
					return "only -i, -t and -d can be combined"
				}
			}
			continue
		}
		switch string(word) {
		case "--rm":
			continue // command-line containers always go away on exit
		case "--interactive":
			c.Interactive = true
			continue
		case "--tty":
			c.TTY = true
			continue
		case "--detach":
			c.Detach = true
			continue
		}
		flag, value := cut(word, '=')
		if len(word) > 2 && word[1] != '-' && word[2] != '=' {
			flag, value = word[:2], word[2:]
		}
		switch string(flag) {
		case "-e", "--env", "-p", "--publish", "-v", "--volume", "--mount", "--name", "-m", "--memory", "--cpus":
		default:
			return "unknown option, see timmy run --help"
		}
		if value == nil {
			value, args, problem = next(args)
			if problem != "" {
				return problem
			}
		}
		if len(value) == 0 {
			return "timmy run option needs a value"
		}
		switch string(flag) {
		case "-e", "--env":
			problem = c.set([]byte("env"), value)
		case "-p", "--publish":
			problem = c.set([]byte("forward"), value)
		case "-v", "--volume":
			problem = c.volume(value)
		case "--mount":
			problem = c.longMount(value)
		case "--cpus":
			problem = c.set([]byte("cpus"), value)
		case "-m", "--memory":
			scale := 1
			switch value[len(value)-1] {
			case 'g', 'G':
				scale = 1024
				value = value[:len(value)-1]
			case 'm', 'M':
				value = value[:len(value)-1]
			}
			n, ok := number(value, 1, MaxMemory/scale)
			if !ok || n*scale < MinMemory {
				return "memory must be 64m to 64g"
			}
			c.Memory = n * scale
		case "--name":
			if c.Name != nil {
				return "name is there twice"
			}
			if !InstanceName(value) {
				return "invalid container name"
			}
			c.Name = value
		}
		if problem != "" {
			return problem
		}
	}
	if c.Run == nil {
		return "timmy run needs an image"
	}
	return c.validate()
}
