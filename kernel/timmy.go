//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
)

const timmyHelp = `timmy run [OPTIONS] IMAGE [COMMAND [ARG...]]
  -i, -t, -it         keep input open, allocate a terminal, or both
  -d, --detach        run in the background (attach ID to connect)
  --name NAME         choose a name for ps, log and kill
  -e NAME=VALUE       set an environment variable
  -p [IP:]HOST:PORT   publish a port (append /udp for UDP, default TCP)
  -v NAME:/path[:ro]  keep a directory on a named volume
  -v ./dir:/path[:ro] share a host directory or file under /mnt
  --mount SPEC        type=volume|bind,src=NAME,dst=/path[,readonly]
  -m SIZE, --cpus N   memory in MiB or with m/g suffix, and CPUs (default 1g, 1)
  --rm                remove on exit (always, keeping named volumes)
timmy port NAME        list published ports
timmy [compose] exec [-it|-T] NAME COMMAND [ARG...]
timmy login [-u USER] [--password-stdin] [REGISTRY] | timmy logout [REGISTRY]
  timmy compose login and timmy registry login share this session until logout or reboot.
timmy compose [-f FILE] [--env-file FILE] [--profile NAME] [-p PROJECT]
  up [-d | --exit-code-from SERVICE] [SERVICE...]
  run | config [-q | --services | --images | --profiles | --volumes]
  ps [SERVICE...] | logs [SERVICE...] | port [--protocol udp] SERVICE PORT | down
timmy volume ls | create NAME [MIB] | rm NAME
`

func commandShell() *shell.Shell {
	if capture.active {
		return &remoteShell
	}
	return &console
}

func commandError(message string) {
	commandShell().Failed = true
	printText(message)
}

func timmyCommand(args []byte) shell.Action {
	if !bundledGuest([]byte("timmy")) {
		printText("This image has no Timmy.\n")
		return shell.Continue
	}
	cmd, rest := shell.Word(args)
	first, more := shell.Word(rest)
	if (string(cmd) == "compose" || string(cmd) == "registry") && (string(first) == "login" || string(first) == "logout") {
		cmd, args = first, rest
	}
	switch string(cmd) {
	case "login", "logout", "exec":
	case "compose":
		if args = composeCommand(rest, commandShell().Expanded[:]); args == nil {
			return shell.Continue
		}
	case "port":
		if len(first) == 0 || len(more) != 0 {
			commandError("usage: timmy port NAME\n")
		} else if p := findProcess(first); p != nil {
			p.printPorts(nil)
		} else {
			commandShell().Failed = true
		}
		return shell.Continue
	case "volume":
		timmyVolume(rest)
		return shell.Continue
	case "run":
		if len(first) == 0 || string(first) == "--help" || string(first) == "-h" {
			printText(timmyHelp)
			return shell.Continue
		}
	default:
		if len(cmd) != 0 && string(cmd) != "help" && string(cmd) != "--help" && string(cmd) != "-h" {
			commandShell().Failed = true
		}
		printText(timmyHelp)
		return shell.Continue
	}
	// Pass the complete line to the launcher, including the quotes.
	for len(args) > 0 && args[0] == ' ' {
		args = args[1:]
	}
	p := launch(nil, args, nil, nil)
	if p == nil {
		commandShell().Failed = true
		return shell.Continue
	}
	if !p.config.Detach && !capture.active {
		printText("Starting ")
		printBytes(nameOf(&p.name))
		printText(". Ctrl-T to detach, Ctrl-] to stop.\n")
		p.attach()
		return shell.Attached
	}
	if p.config.Detach {
		printText("Detached process ")
	} else {
		printText("Started process ")
	}
	printNumber(uint64(p.slot + 1))
	printText(" (")
	printBytes(nameOf(&p.name))
	printText(").\n")
	return shell.Continue
}

// nameContainer keeps a temporary process separate from a saved or running
// guest. Like other guests, it can be addressed by name or by its slot.
func (p *process) nameContainer() bool {
	var buf [fs.MaxName]byte
	n := copy(buf[:], p.config.Name)
	if project := &p.config.Project; project.Action != nil && string(project.Action) != "config" && project.Exec == nil {
		n = project.ID(buf[:])
	}
	if n == 0 {
		n = copy(buf[:], "timmy-")
		n += decimal(buf[n:], p.pid)
	}
	name := buf[:n]
	for _, q := range processes {
		if q != nil && string(nameOf(&q.name)) == string(name) {
			return false
		}
	}
	for i := range revivals {
		if string(nameOf(&revivals[i].name)) == string(name) {
			return false
		}
	}
	fileSize := n + copy(buf[n:], guest.Suffix)
	if _, err := volume.Stat(buf[:fileSize]); err == fs.OK {
		return false
	}
	copy(p.name[:], name)
	return true
}

const defaultVolumeMiB = 4096

func timmyVolume(args []byte) {
	op, name, size, ok := words3(args)
	if ok {
		switch string(op) {
		case "ls", "list":
			if len(name) == 0 {
				volumeCommand(nil)
				return
			}
		case "rm":
			if guest.VolumeName(name) && len(size) == 0 {
				manageVolume(op, name, size)
				return
			}
		case "create":
			if guest.VolumeName(name) {
				if len(size) == 0 {
					size = []byte("4096")
				}
				if parseNumber(size, 1<<20) < defaultVolumeMiB {
					commandError("Timmy needs at least 4096 MiB.\n")
					return
				}
				manageVolume(op, name, size)
				return
			}
		}
	}
	commandError("usage: timmy volume ls | create NAME [MIB] | rm NAME\n")
}

type diskRequest struct {
	unit   *unit
	store  *volumeStore
	name   []byte
	create bool
}

// Only an explicitly requested, non-external named volume may be created.
// A saved guest must never silently replace missing data with an empty disk.
func (d *diskRequest) checkVolume(auto bool, count int) string {
	s := d.store
	if s == nil {
		return "No such disk for the volume."
	}
	s.Lock()
	i, err := s.Find(d.name)
	problem := ""
	if err == fs.NotFound && auto {
		err = s.CanCreate(count, defaultVolumeMiB<<20)
		d.create = err == fs.OK
	} else if err == fs.OK {
		_, kind, size, _ := s.Volume(i)
		if kind != fs.DiskVolume || size < defaultVolumeMiB<<20 {
			problem = "A named volume needs a disk volume of at least 4096 MiB."
		}
	}
	s.Unlock()
	if err != fs.OK {
		return err.String()
	}
	return problem
}

func (p *process) printPorts(project *guest.Project) bool {
	found := false
	for _, f := range p.config.Forwards[:p.config.ForwardCount] {
		if f.Service != 0 {
			name := p.config.Args[f.Service-1]
			if project != nil && !project.Selects(name) {
				continue
			}
			if project == nil || project.Port == 0 {
				printBytes(name)
				printText("  ")
			}
		}
		if project != nil && project.Port != 0 {
			if project.Port != f.Guest || project.UDP != f.UDP {
				continue
			}
		} else {
			printNumber(uint64(f.Guest))
			if f.UDP {
				printText("/udp")
			} else {
				printText("/tcp")
			}
			printText(" -> ")
		}
		printIP(f.IP)
		put(':')
		printNumber(uint64(f.Host))
		put('\n')
		found = true
	}
	return found
}
