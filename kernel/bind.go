//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
)

// An ordinary bind delegates one subtree on one filesystem. When a USB
// disk goes away a replacement reusing its label must not inherit access.
type binding struct {
	root [fs.HostPath]byte
	n    int
	id   fs.UUID
	dir  bool
}

func (b *binding) prepare(name []byte, temporary bool) bool {
	cwd := []byte(shell.Home)
	if temporary {
		cwd = commandShell().Directory()
	}
	root := shell.Resolve(cwd, name, b.root[:])
	if len(root) == 0 || !guest.BindSource(root) {
		return false
	}
	d, path, err := hostPath(root, false)
	if err != 0 || !d.UUID.Valid() || len(path) == 0 {
		return false
	}
	f, why := d.Stat(path)
	if why != fs.OK {
		return false
	}
	b.n, b.id, b.dir = len(root), d.UUID, f.Directory
	return true
}

func (p *process) binding(name []byte, op uint64) *binding {
	d, _, err := hostPath(name, false)
	if err != 0 {
		return nil
	}
	write := op != fs.HostStat && op != fs.HostRead && op != fs.HostList && op != fs.HostSpace
	for i := 0; i < p.config.DiskCount; i++ {
		b := &p.binds[i]
		if b.n == 0 || b.id != d.UUID || len(name) < b.n || string(name[:b.n]) != string(b.root[:b.n]) {
			continue
		}
		if write && p.config.Mounts[i].ReadOnly {
			continue
		}
		if len(name) == b.n {
			// A share may not rename or unlink its own mount point.
			if write && (b.dir || op != fs.HostWrite && op != fs.HostResize && op != fs.HostAttrs) {
				continue
			}
		} else if !b.dir || name[b.n] != '/' {
			continue
		}
		return b
	}
	return nil
}
