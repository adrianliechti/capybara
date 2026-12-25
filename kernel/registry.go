//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

// There is no plaintext registry configuration file on a management disk.
// Only a bundled Timmy launcher can retrieve a credential. It is never set
// in a guest environment or a saved machine configuration.
type registryLogin struct {
	server [guest.MaxRegistry]byte
	data   [guest.MaxCredential]byte
	size   int
}

func (p *process) registry(t *thread) uint64 {
	x := &t.x
	op := x[1]
	auth := p.temporary && p.config.Login.Action != nil
	switch op {
	case guest.AuthRead:
		if p.config.Run == nil {
			return accessDenied
		}
	case guest.AuthWrite:
		if !auth || string(p.config.Login.Action) != "login" || x[5] == 0 {
			return accessDenied
		}
	case guest.AuthDelete:
		if !auth || string(p.config.Login.Action) != "logout" {
			return accessDenied
		}
	default:
		return invalid
	}
	if x[3] < 1 || x[3] > guest.MaxRegistry || x[5] > guest.MaxCredential {
		return invalid
	}
	server := p.user(x[2], x[3], vm.Read)
	if server == nil {
		return badAddress
	}
	var key [guest.MaxRegistry]byte
	copy(key[:], server)
	var free *registryLogin
	for i := range remote.logins {
		e := &remote.logins[i]
		if e.size == 0 {
			if free == nil {
				free = e
			}
			continue
		}
		if e.server != key {
			continue
		}
		if op == guest.AuthDelete {
			*e = registryLogin{}
			return 0
		}
		if op == guest.AuthRead {
			if int(x[5]) < e.size {
				return invalid
			}
			data := p.user(x[4], x[5], vm.Write)
			if data == nil {
				return badAddress
			}
			return uint64(copy(data, e.data[:e.size]))
		}
		free = e
		break
	}
	if op != guest.AuthWrite {
		return 0
	}
	if free == nil {
		return noSpace
	}
	data := p.user(x[4], x[5], vm.Read)
	if data == nil {
		return badAddress
	}
	clear(free.data[:])
	free.server, free.size = key, copy(free.data[:], data)
	return 0
}
