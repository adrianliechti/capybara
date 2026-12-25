//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// composeCommand returns true when the command needs a launcher. The
// other commands work even after the user removes the Compose file.
func composeCommand(args []byte) bool {
	var project guest.Project
	if problem := project.Parse(args); problem != "" {
		printText(problem)
		put('\n')
		return false
	}
	switch string(project.Action) {
	case "up", "run", "config":
		return true
	}
	var buf [fs.MaxName]byte
	name := buf[:project.ID(buf[:])]
	if string(project.Action) == "logs" {
		printLog(name)
		return false
	}
	for _, q := range processes {
		if q == nil || !q.temporary || q.config.Project.Action == nil || q.name != buf {
			continue
		}
		switch string(project.Action) {
		case "ps":
			printBytes(name)
			put('\n')
			for i, service := range q.config.Args[:q.config.ArgCount] {
				printBytes(service)
				printText("  ")
				printText(guest.Stage(q.stage[i]))
				put('\n')
			}
			q.printPorts()
		default:
			// Ctrl-C asks the supervisor to stop services in reverse order.
			q.consoleByte(3)
			q.kick()
			printText("Stopping ")
			printBytes(name)
			printText(".\n")
		}
		return false
	}
	printText("Project is not running.\n")
	return false
}

// The bundled launcher reads YAML in user space. It sends one list of
// resources, checked exactly as for a single run, before booting any service.
// Only named volumes can be requested. No host paths or whole drives.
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
	problem := config.Parse(p.plan[:n])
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
