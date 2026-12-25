//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// An exec has its own foreground console. Its owner is the exact launcher
// PID selected at the command line. Slot or name reuse grants no access.
type execSession struct {
	owner, service uint64
	claimed        bool
	result         uint64 // exit status plus one once the owner has drained output
}

func (p *process) linkExec() string {
	project := &p.config.Project
	compose := project.File != nil
	var request guest.Exec
	// Parse a copy because the launcher still needs the original quotes.
	if err := request.Parse(p.plan[:copy(p.plan[:], project.Exec)], compose); err != "" {
		return err
	}
	var name [48]byte
	if compose {
		project.ID(name[:])
	} else {
		copy(name[:], request.Name)
	}
	for _, q := range processes {
		if q == nil || q.exited || !q.temporary || q.name != name || q.config.Run == nil || q.config.Image != nil {
			continue
		}
		if compose {
			if q.config.Project.Action == nil {
				break
			}
			for i, service := range q.config.Args[:q.config.ArgCount] {
				if string(service) == string(request.Name) && q.acceptsExec(uint64(i+1)) {
					p.session = execSession{owner: q.pid, service: uint64(i + 1)}
					return ""
				}
			}
			break
		}
		if q.config.Project.Action == nil {
			p.session = execSession{owner: q.pid}
			return ""
		}
	}
	return "The container or service is not running."
}

func (p *process) acceptsExec(service uint64) bool {
	if service == 0 {
		return p.config.Project.Action == nil
	}
	if service > uint64(p.config.ArgCount) {
		return false
	}
	switch p.stage[service-1] {
	case guest.ServiceRunning, guest.ServiceHealthy, guest.ServiceUnhealthy:
		return true
	}
	return false
}

func (p *process) execSession(t *thread) uint64 {
	op, id, addr, size := t.x[1], t.x[2], t.x[3], t.x[4]
	if op == guest.ExecWait {
		if p.session.owner == 0 {
			return accessDenied
		}
		if p.session.result != 0 {
			return p.session.result
		}
		q := byPID(p.session.owner)
		if q == nil || !p.session.claimed && !q.acceptsExec(p.session.service) {
			return noProcess
		}
		return 0
	}
	if p.config.Run == nil {
		return accessDenied
	}
	if op == guest.ExecAccept {
		for _, q := range processes {
			if q == nil || q.exited || q.session.owner != p.pid || q.session.service != id || q.session.claimed {
				continue
			}
			cmd := q.config.Project.Exec
			if uint64(len(cmd)) > size {
				return invalid
			}
			dst := p.user(addr, uint64(len(cmd)), vm.Write)
			if dst == nil {
				return badAddress
			}
			copy(dst, cmd)
			q.session.claimed = true
			t.second(q.pid)
			return uint64(len(cmd))
		}
		return 0
	}
	q := byPID(id)
	if q == nil || q.session.owner != p.pid || !q.session.claimed || q.session.result != 0 {
		return noProcess
	}
	switch op {
	case guest.ExecInput:
		n := min(size, q.input.Pending())
		if n == 0 {
			return 0
		}
		dst := p.user(addr, n, vm.Write)
		if dst == nil {
			return badAddress
		}
		read, _ := q.input.Read(dst)
		return uint64(read)
	case guest.ExecOutput:
		if attached == q {
			size = min(size, uint64(consoleRoom()/2))
		}
		if size == 0 {
			return 0
		}
		src := p.user(addr, min(size, consoleOutput), vm.Read)
		if src == nil {
			return badAddress
		}
		for _, ch := range src {
			q.emit(ch)
		}
		return uint64(len(src))
	case guest.ExecDone:
		if size > 255 {
			return invalid
		}
		q.session.result = size + 1
		q.kick()
		return 0
	}
	return invalid
}
