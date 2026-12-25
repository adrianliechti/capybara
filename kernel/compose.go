//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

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
	if len(resolved) < 6 || string(resolved[:5]) != "/mnt/" {
		commandError("Select a project under /mnt.\n")
		return nil
	}
	if len(project.File) == 0 || project.File[len(project.File)-1] == '/' {
		resolved = resolved[:len(resolved)+1]
		resolved[len(resolved)-1] = '/'
	}
	project.File = resolved
	switch string(project.Action) {
	case "up", "run", "config", "exec":
		n := copy(dst, "compose -f ")
		n += copy(dst[n:], project.File)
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
	var buf [fs.MaxName]byte
	name := buf[:project.ID(buf[:])]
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
