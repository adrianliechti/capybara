//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
)

// A descriptor or working directory follows its WFS2 node through a rename.
// Never resolve by pathname alone after a hotplug, unlink or replacement.
type hostRef struct {
	data                 [fs.HostPath]byte
	n, prefix, number    int
	disk                 *fs.Volume
	instance, generation uint64
}

const staleHandle = ^uint64(115) // ESTALE

func (h *hostRef) set(path []byte) {
	*h = hostRef{}
	h.n = copy(h.data[:], path)
	if hostDirectory(path) || hostMountFile(path) || hostBinary(path) != nil || string(path) == "/mnt" || string(path) == "/mnt/by-uuid" {
		return
	}
	d, s := mountedPath(path)
	if d == nil {
		return
	}
	h.disk = d
	if len(s) > 0 {
		if item, r := d.Stat(s); r == fs.OK {
			h.number, h.prefix = item.Number, len(path)-len(s)-1
		}
	}
	h.instance, h.generation = d.Identity(h.number)
}

func (h *hostRef) get() []byte {
	path := h.data[:h.n]
	if h.disk == nil {
		return path
	}
	d, _ := mountedPath(path)
	if d == nil || d != h.disk {
		return nil
	}
	id, g := d.Identity(h.number)
	if id == 0 || id != h.instance || g != h.generation {
		return nil
	}
	if h.number != 0 {
		name, r := d.Path(h.number, h.data[h.prefix:])
		if r != fs.OK {
			return nil
		}
		h.n = h.prefix + copy(h.data[h.prefix:], name)
		path = h.data[:h.n]
		// A rename must not confer access to protected files or cross a
		// virtual mount. Re-evaluate both on each use.
		if v, rel, e := hostPath(path, false); e != 0 || v != d || reservedHostPath(v, rel) {
			return nil
		}
	}
	return path
}

func (s *hostSession) path(f *description) []byte { return s.paths[-1-f.owner].get() }

// Reserve the shell's virtual entries even through /mnt/by-uuid.
func reservedHostPath(d *fs.Volume, path []byte) bool {
	for i, c := range path {
		if c == '/' {
			path = path[:i]
			break
		}
	}
	if string(path) == fs.VolumeDir {
		return true
	}
	if d == volume {
		switch string(path) {
		case "bin", "dev", "proc", "etc", "mnt":
			return true
		}
	}
	return false
}
