//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

// A project at the root of a disk must get the same default name from
// both mount paths, even if its label changes. Project files below a
// subdirectory already use the directory's name. Resolve the full UUID
// before shortening it for display and generated volume names.
func composeRoot(project *guest.Project) bool {
	dir := project.Directory()
	key, rest := guest.SplitMount(dir)
	if len(key) == 0 || string(key) == "/" || len(rest) != 0 {
		return true
	}
	d := mountedStore(key)
	if d == nil {
		return true // logs and down can still work without the disk
	}
	if d == &store {
		// The suffix is either / for discovery or /FILE for an explicit file.
		project.File = project.File[len(dir):]
		return true
	}
	id := d.key(true)
	if lookupMount(id, true) != d {
		return project.Name != nil
	}
	if project.Name == nil {
		for i := 1; i <= len(units); i++ {
			if other := mountStore(i); other != nil && other != d && string(other.files.UUID[:8]) == string(id[:8]) {
				return false
			}
		}
	}
	// The path buffer has room for a mount plus one file component.
	const prefix = guest.MountRoot + guest.ByUUID
	n := len(prefix) + len(id)
	file := project.File[len(dir):]
	project.File = project.File[:n+len(file)]
	copy(project.File[n:], file)
	copy(project.File, prefix)
	copy(project.File[len(prefix):], id)
	return true
}

// Options on the command line are relative to the shell. Pass files
// to the launcher relative to the first Compose file, even when the
// two paths use different aliases for the same disk.
func composeInput(dir, name, buf []byte) []byte {
	disk, root := mountedPath(dir)
	if disk == nil {
		return nil
	}
	source, path := mountedPath(shell.Resolve(commandShell().Directory(), name, buf))
	if disk != source || len(path) <= len(root) {
		return nil
	}
	if len(root) != 0 {
		if string(path[:len(root)]) != string(root) || path[len(root)] != '/' {
			return nil
		}
		path = path[len(root)+1:]
	}
	return path
}

// composeCommand returns a launch command for up, run and config. The
// other commands work even after the user removes the Compose file.
func composeCommand(args, dst []byte) []byte {
	var project guest.Project
	if problem := project.Parse(args); problem != "" {
		commandError(problem)
		put('\n')
		return nil
	}
	var path [fs.HostPath + 1]byte
	resolved := shell.Resolve(commandShell().Directory(), project.File, path[:fs.HostPath])
	if len(resolved) > 1 && (len(project.File) == 0 || project.File[len(project.File)-1] == '/') {
		resolved = resolved[:len(resolved)+1]
		resolved[len(resolved)-1] = '/'
	}
	project.File = resolved
	if key, _ := guest.SplitMount(project.Directory()); key == nil {
		commandError("Select a project on a mounted filesystem.\n")
		return nil
	}
	if !composeRoot(&project) {
		commandError("Ambiguous disk identity, choose a project name with -p.\n")
		return nil
	}
	var buf [fs.MaxName]byte
	name := buf[:project.ID(buf[:])]
	if len(name) == 0 {
		commandError("Choose a project name with -p for this directory.\n")
		return nil
	}
	switch string(project.Action) {
	case "up", "run", "config", "exec":
		n := copy(dst, "compose -f ")
		n += copy(dst[n:], project.File)
		var scratch [fs.HostPath]byte
		for _, option := range project.Options[:project.OptionCount] {
			value := option.Value
			if option.Flag != "--profile" {
				value = composeInput(project.Directory(), value, scratch[:])
				if len(value) == 0 {
					commandError("Compose input files must be inside the project directory.\n")
					return nil
				}
			}
			n += copy(dst[n:], " ")
			n += copy(dst[n:], option.Flag)
			n += copy(dst[n:], " ")
			n += copy(dst[n:], value)
		}
		if project.Name != nil {
			n += copy(dst[n:], " -p ")
			n += copy(dst[n:], project.Name)
		}
		n += copy(dst[n:], " ")
		n += copy(dst[n:], project.Action)
		if project.Exec != nil {
			if n+1+len(project.Exec) > guest.MaxConfig {
				commandError("command too long\n")
				return nil
			}
			n += copy(dst[n:], " ")
			n += copy(dst[n:], project.Exec)
		}
		if project.ExitFrom != nil {
			n += copy(dst[n:], " --exit-code-from ")
			n += copy(dst[n:], project.ExitFrom)
		}
		if project.List != nil {
			n += copy(dst[n:], " ")
			n += copy(dst[n:], project.List)
		}
		if project.Detached {
			n += copy(dst[n:], " -d")
		}
		if project.Quiet {
			n += copy(dst[n:], " -q")
		}
		for _, service := range project.Services[:project.Count] {
			n += copy(dst[n:], " ")
			n += copy(dst[n:], service)
		}
		if n > guest.MaxConfig {
			commandError("command too long\n")
			return nil
		}
		return dst[:n]
	}
	if string(project.Action) == "logs" {
		printSelectedLog(name, &project)
		return nil
	}
	for _, q := range processes {
		if q == nil || !q.temporary || q.config.Project.Action == nil || q.name != buf {
			continue
		}
		switch string(project.Action) {
		case "port":
			if !q.printPorts(&project) {
				commandError("The service does not publish that port.\n")
			}
		case "ps":
			printBytes(name)
			put('\n')
			for i, service := range q.config.Args[:q.config.ArgCount] {
				if !project.Selects(service) {
					continue
				}
				printBytes(service)
				printText("  ")
				printText(guest.Stage(q.stage[i]))
				put('\n')
			}
			q.printPorts(&project)
		default:
			// Ctrl-C asks the supervisor to stop services in reverse order.
			q.consoleByte(3)
			q.kick()
			printText("Stopping ")
			printBytes(name)
			printText(".\n")
		}
		return nil
	}
	if string(project.Action) == "port" {
		commandShell().Failed = true
	}
	printText("Project is not running.\n")
	return nil
}

// The bundled launcher reads YAML in user space. It sends one list of
// resources, checked exactly as for a single run, before booting any service.
// Shares use the same mount checks as timmy run. Never pass whole drives.
func (p *process) projectControl(t *thread) uint64 {
	x := &t.x
	if x[1] != 0 {
		if x[1] > uint64(p.config.ArgCount) || x[2] > guest.ServiceFailed {
			return invalid
		}
		p.stage[x[1]-1] = byte(x[2])
		return 0
	}
	if p.config.Run != nil || string(p.config.Project.Action) == "config" || x[3] > guest.MaxConfig {
		return invalid
	}
	src := p.user(x[2], x[3], vm.Read)
	if src == nil {
		return badAddress
	}
	n := copy(p.plan[:], src)
	var config guest.Config
	problem := config.ParseProject(p.plan[:n])
	if problem == "" {
		if string(config.Run) != "compose" || config.Image != nil || config.Own || config.ArgCount < 1 || config.ArgCount > guest.MaxServices {
			return invalid
		}
		for _, m := range config.Mounts[:config.DiskCount] {
			if m.Target == nil {
				return accessDenied
			}
		}
		problem = p.resources(&config, x[4])
	}
	if problem != "" {
		dst := p.user(x[5], 256, vm.Write)
		if dst == nil {
			return badAddress
		}
		return uint64(copy(dst, problem))
	}
	config.Project, config.Detach = p.config.Project, p.config.Detach
	p.config = config
	p.limit = uint64(config.Memory)<<20 + guestOverhead
	return 0
}
