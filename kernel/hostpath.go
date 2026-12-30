//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media"
)

// A descriptor or working directory follows its node through a rename.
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
	if m, rel := externalMount(path); m != nil {
		// Only keep a number. The mount's frame is freed on unplug.
		h.instance, h.prefix = uint64(m.instance), len(path)-len(rel)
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
		if h.instance != 0 {
			if m, _ := externalMount(path); m == nil || uint64(m.instance) != h.instance {
				return nil
			}
		}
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

func (s *hostSession) path(f *description) []byte { return s.ref(-1 - f.owner).get() }

// External drivers operate on paths. A rename or unlink from any client
// (including SFTP and recovery) must also update the native shell's paths.
// All host operations run serially on CPU 0. Fork shares the descriptions
// but each process has its own working directory.
func mediaMoved(v *media.Volume, from, to []byte) {
	for i := len(units) + 1; i < mountCount(); i++ {
		m := externalAt(i)
		if m == nil || &m.Volume != v {
			continue
		}
		export.moved(m, from, to)
		for j, p := range processes {
			if p == nil || !p.hostShell() {
				continue
			}
			p.hostCwd.moved(m, from, to)
			shared := false
			for _, prev := range processes[:j] {
				if prev != nil && prev.host == p.host {
					shared = true
					break
				}
			}
			if !shared {
				for k := range p.app.fileEnd {
					if f := p.app.description(k); f.refs != 0 && hostFD(f) {
						p.host.ref(k).moved(m, from, to)
					}
				}
			}
		}
		return
	}
}

// The number of bytes consumed can differ between two spellings of the
// same case-insensitive name. Compare whole components, including parents.
func mediaPrefix(m *external, path, prefix []byte) int {
	for at := 0; ; {
		end := at
		for end < len(path) && path[end] != '/' {
			end++
		}
		n := 0
		for n < len(prefix) && prefix[n] != '/' {
			n++
		}
		if !m.SameName(path[at:end], prefix[:n]) {
			return -1
		}
		if n == len(prefix) {
			return end
		}
		if end == len(path) {
			return -1
		}
		at, prefix = end+1, prefix[n+1:]
	}
}

func (h *hostRef) moved(m *external, from, to []byte) {
	if h.disk != nil || h.instance != uint64(m.instance) || h.n <= h.prefix {
		return
	}
	path := h.data[h.prefix:h.n]
	n := mediaPrefix(m, path, from)
	if n < 0 {
		if len(to) != 0 && mediaPrefix(m, path, to) >= 0 {
			h.n = 0 // replaced
		}
		return
	}
	if len(to) == 0 || h.n-n+len(to) >= len(h.data) {
		h.n = 0 // removed or no longer representable
		return
	}
	copy(h.data[h.prefix+len(to):], path[n:])
	copy(h.data[h.prefix:], to)
	h.n += len(to) - n
}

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
