package compositor

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Entry is a program in the launcher.
type Entry struct {
	Name    string
	Comment string
	Words   string // that find it as well
	Exec    []string
	Dir     string
}

// Applications reads the desktop entries in the data directories of XDG.
func Applications() []Entry {
	dirs := os.Getenv("XDG_DATA_DIRS")
	if dirs == "" {
		dirs = "/usr/local/share:/usr/share"
	}
	home := os.Getenv("XDG_DATA_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".local/share")
	}
	seen := map[string]bool{}
	var list []Entry
	for _, dir := range append([]string{home}, filepath.SplitList(dirs)...) {
		files, _ := filepath.Glob(filepath.Join(dir, "applications", "*.desktop"))
		for _, file := range files {
			if id := filepath.Base(file); !seen[id] {
				seen[id] = true
				if data, err := os.ReadFile(file); err == nil {
					if e, ok := parseEntry(string(data)); ok {
						list = append(list, e)
					}
				}
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name) })
	return list
}

func parseEntry(text string) (e Entry, ok bool) {
	in, terminal, try := false, false, ""
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = line == "[Desktop Entry]"
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !in || !found {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "Type":
			if value != "Application" {
				return e, false
			}
		case "Name":
			e.Name = value
		case "Comment":
			e.Comment = value
		case "Keywords":
			e.Words = strings.ReplaceAll(value, ";", " ")
		case "Path":
			e.Dir = value
		case "TryExec":
			try = value
		case "Terminal":
			terminal = value == "true"
		case "NoDisplay", "Hidden":
			if value == "true" {
				return e, false
			}
		case "Exec":
			e.Exec = splitExec(value)
		}
	}
	if try != "" {
		if _, err := exec.LookPath(try); err != nil {
			return e, false
		}
	}
	if terminal && len(e.Exec) > 0 {
		e.Exec = append([]string{"terminal"}, e.Exec...)
	}
	return e, e.Name != "" && len(e.Exec) > 0
}

// splitExec takes the quotes and the field codes out of a command.
func splitExec(s string) []string {
	var args []string
	var word strings.Builder
	quoted, some := false, false
	flush := func() {
		if some {
			args = append(args, word.String())
		}
		word.Reset()
		some = false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"':
			quoted, some = !quoted, true
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(s[i])
			some = true
		case c == ' ' && !quoted:
			flush()
		case c == '%' && i+1 < len(s):
			i++
			if s[i] == '%' {
				word.WriteByte('%')
				some = true
			}
		default:
			word.WriteByte(c)
			some = true
		}
	}
	flush()
	return args
}

// search returns the entries that fit a text, the best first, and the text
// itself as a command when it starts with the name of a program.
func search(all []Entry, text string) []Entry {
	command := strings.TrimSpace(text)
	text = strings.ToLower(command)
	if text == "" {
		return all
	}
	var by [4][]Entry
	for _, e := range all {
		name := strings.ToLower(e.Name)
		switch {
		case strings.HasPrefix(name, text):
			by[0] = append(by[0], e)
		case strings.Contains(name, " "+text):
			by[1] = append(by[1], e)
		case strings.Contains(name, text):
			by[2] = append(by[2], e)
		case strings.Contains(strings.ToLower(e.Comment+" "+e.Words), text):
			by[3] = append(by[3], e)
		}
	}
	found := append(append(append(by[0], by[1]...), by[2]...), by[3]...)
	if args := splitExec(command); len(found) == 0 && len(args) > 0 {
		if _, err := exec.LookPath(args[0]); err == nil {
			found = append(found, Entry{Name: command, Comment: "Run", Exec: args})
		}
	}
	return found
}

// start_ runs a program on this desktop.
func (s *Server) start_(e Entry) {
	cmd := exec.Command(e.Exec[0], e.Exec[1:]...)
	cmd.Dir = e.Dir
	if cmd.Dir == "" {
		cmd.Dir = os.Getenv("HOME")
	}
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY="+s.opt.Socket, "XDG_SESSION_TYPE=wayland", "DISPLAY=")
	cmd.Env = append(cmd.Env, s.opt.Env...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.logf("%s: %v", e.Name, err)
		return
	}
	go func() {
		if err := cmd.Wait(); err != nil {
			s.logf("%s: %v", e.Name, err)
		}
	}()
}

// Start runs a program from outside.
func (s *Server) Start(e Entry) { s.start_(e) }
