//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/fs"

// Small mount tables fit in the unused part of a descriptor's hostRef.
// Partitioned drives can need more space, especially with UUID-only
// selectors. Keep larger snapshots in the same fixed shell frame.
type largeMountTable struct {
	owner *description
	data  [(1 + maxUnits*mediaPerUnit) * 144]byte
}

func (s *hostSession) extendTable(f *description, prefix []byte) []byte {
	for i := range s.tables {
		t := &s.tables[i]
		if old := t.owner; old != nil && old.refs > 0 && len(old.program) != 0 && &old.program[0] == &t.data[0] {
			continue
		}
		t.owner = f
		copy(t.data[:], prefix)
		return t.data[:]
	}
	return nil
}

// Resolve each operation anew. A shell may see external media without
// acquiring the SSH administrator's access to WFS2 settings and secrets.
type hostMount struct {
	disk  *fs.Volume
	media *external
}

func hostMountAt(path []byte) (hostMount, []byte, uint64) {
	if m, rel := externalMount(path); m != nil {
		return hostMount{media: m}, rel, 0
	}
	d, rel, err := hostPath(path, false)
	return hostMount{disk: d}, rel, err
}

func (t hostMount) readOnly() bool {
	if t.media != nil {
		return t.media.ReadOnly()
	}
	return t.disk.ReadOnly()
}

// Protect mount roots, virtual entries and WFS2's block volume namespace.
func (t hostMount) writable(rel []byte) uint64 {
	if len(rel) == 0 || t.readOnly() || t.disk != nil && reservedHostPath(t.disk, rel) {
		return readOnlyFS
	}
	return 0
}

func hostWrite(path []byte) (hostMount, []byte, uint64) {
	t, rel, err := hostMountAt(path)
	if err == 0 {
		err = t.writable(rel)
	}
	return t, rel, err
}

func (t hostMount) io(rel []byte, op, off uint64, data []byte) (int, fs.Result) {
	if t.media != nil {
		return t.media.HostIO(op, rel, off, data, fileTime())
	}
	return t.disk.HostIO(op, rel, off, data, fileTime())
}

func (t hostMount) create(rel []byte, dir bool, mode uint64) fs.Result {
	if t.media != nil {
		return t.media.Create(rel, dir, mode, fileTime())
	}
	if dir {
		return t.disk.CreateDirectory(rel, mode, fileTime())
	}
	if r := t.disk.CreateFile(rel, mode, fileTime(), true); r != fs.OK {
		return r
	}
	return t.disk.Commit()
}

func (t hostMount) rename(rel []byte, to hostMount, dest []byte, replace bool) uint64 {
	if t != to {
		return ^uint64(17) // EXDEV, so mv can copy between mounts
	}
	if t.media != nil {
		return fileError(t.media.Rename(rel, dest, replace, fileTime()))
	}
	if replace {
		return fileError(t.disk.ReplaceFile(rel, dest))
	}
	return fileError(t.disk.Rename(rel, dest))
}
