package fs

// File operations of the management service. Block volumes have a
// separate interface.
const (
	HostStat = iota
	HostList
	HostRead
	HostPut
	HostCreate
	HostWrite
	HostResize
	HostMkdir
	HostUnlink
	HostRmdir
	HostRename
	HostAttrs
	HostSpace
	HostAppend
	HostReplace
	HostConfig     // does this path name a saved guest on the main disk?
	HostWritePages // atomic, ordered list of aligned overwrites on an existing file
	HostReadDir    // external directory entries starting at the given index, with a mount instance
)

// The SSH service can open a private transfer descriptor. An import
// becomes a named volume only after it has called CopyPublish.
const (
	CopyDisk = iota
	CopyImage
	CopySnapshot
	CopyPublish
)

// HostPath includes the /mnt/DEVICE/ prefix and room for the final NUL.
const HostPath = (MaxName+1)*(MaxDepth+1) + 64
const HostName = 255          // external filesystems can have longer names than WFS2
const HostPutLimit = 16 << 20 // one atomic upload
// A page request consists of a little-endian byte offset and one page.
// Offsets must be strictly increasing. The result counts encoded bytes.
const HostPageSize = 4096
const HostPageLimit = 32

const HostDir = 040000
const HostBlock = 1 << 16
const HostImage = 1 << 17
const HostReadOnly = 1 << 18 // the share has no write grant

// A handle opened on removable media sends the mount instance in the
// upper half of its operation word. A path by itself could name a new
// disk after a hot swap, even when the replacement is an exact clone.
const HostInstanceShift = 32

// The private share service uses the instance field for a file handle
// relative to the export. Zero never identifies a live file.
const (
	ShareRoot  = 1
	ShareShift = 24 // high byte distinguishes successive named exports
	ShareMask  = 1<<ShareShift - 1
)

// ShareHandles belongs to a single mount and export. Start with the
// existing slot numbers. Every subsequent reuse gets a fresh number from
// a mount-wide sequence, even if the same slot is reused thousands of
// times. No persistent fields or per-export file tables are needed.
type ShareHandles struct {
	mount, start uint64
}

func (v *Volume) ShareHandles() ShareHandles {
	if v.ids == nil || !v.Mounted() {
		return ShareHandles{}
	}
	return ShareHandles{v.ids.mount, v.ids.serial}
}

func (h ShareHandles) Handle(v *Volume, number int) uint32 {
	mount, g := v.Identity(number)
	if mount == 0 || mount != h.mount {
		return 0
	}
	if g <= h.start {
		return uint32(number) + 1
	}
	if g-h.start > ShareMask-MaxFiles-1 {
		return 0
	}
	return uint32(g-h.start) + MaxFiles + 1
}

// Number returns zero for a stale handle. The caller checks the mount
// and verifies that the live node is still below the exported directory.
func (h ShareHandles) Number(v *Volume, id uint32) int {
	if id <= ShareRoot || id > ShareMask || h.mount == 0 || v.ids == nil || v.ids.mount != h.mount || !v.Mounted() {
		return 0
	}
	if id <= MaxFiles+1 {
		if n := int(id) - 1; h.Handle(v, n) == id {
			return n
		}
		return 0
	}
	want := h.start + uint64(id-MaxFiles-1)
	for i, g := range v.ids.generation[:] {
		if g == want {
			return i + 1
		}
	}
	return 0
}

const VolumeDir = ".volumes"

// HostEntry has the same layout in the kernel and the management service.
type HostEntry struct {
	Size, Modified, Mode uint64
	Instance             uint32
	Name                 [HostName]byte
	GroupWrites          bool   // concurrent positioned writes can share a commit
	Change               uint32 // share change counter, in the existing tail padding
}

func (e *HostEntry) Directory(name []byte) {
	// A stat may supply a full mount path, which can exceed MaxName.
	// Store just the component a listing of the parent would return.
	if len(name) > 1 && name[0] == '/' {
		i := len(name)
		for name[i-1] != '/' {
			i--
		}
		name = name[i:]
	}
	*e = HostEntry{Mode: HostDir | 0755}
	copy(e.Name[:], name)
}

// BlockPath recognizes the read-only view of the volume table. An
// ordinary directory on an older disk takes precedence until renamed.
func (v *Volume) BlockPath(path []byte) ([]byte, bool) {
	if len(path) < len(VolumeDir) || string(path[:len(VolumeDir)]) != VolumeDir ||
		len(path) > len(VolumeDir) && path[len(VolumeDir)] != '/' ||
		v.UnixNames || !v.Mounted() || v.store == nil || !v.store.Mounted() ||
		v.child(0, path[:len(VolumeDir)]) >= 0 {
		return nil, false
	}
	return path[min(len(path), len(VolumeDir)+1):], true
}

// NextBlock copies a record and returns the next slot and the name
// length. A zero length marks the end. Never expose the internal file
// area, raw blocks or a pointer to a mutable volume map.
func (v *Volume) NextBlock(at int, name []byte, e *HostEntry) (int, int) {
	if v.Guard != nil {
		v.Guard.Lock()
	}
	n := 0
	for at < MaxVolumes && v.store != nil {
		title, kind, size, _ := v.store.Volume(at)
		at++
		if title == nil || kind == FilesVolume || len(name) != 0 && string(title) != string(name) {
			continue
		}
		*e = HostEntry{Size: size, Mode: HostBlock}
		if kind == ImageVolume {
			e.Mode |= HostImage
		}
		n = copy(e.Name[:], title)
		break
	}
	if v.Guard != nil {
		v.Guard.Unlock()
	}
	return at, n
}

func (v *Volume) Describe(e *HostEntry, f Info) {
	*e = HostEntry{Size: f.Size}
	e.Mode, e.Modified = v.Attributes(f.Number)
	if f.Directory {
		e.Mode |= HostDir
	}
	copy(e.Name[:], f.Name)
}

// AdminTree reserves two main-disk subtrees for local and SSH administrators.
// Check the path after resolving the disk, including its UUID alias.
func AdminTree(path []byte) bool {
	for i, ch := range path {
		if ch == '/' {
			path = path[:i]
			break
		}
	}
	return string(path) == ".ssh" || string(path) == "update"
}

// WifiKey stores the saved network and its key on the main disk.
const WifiKey = "wifi.key"

// ManagementFile keeps the host's own credentials and settings out of file
// transfers and Compose. These names are reserved only at the root.
func ManagementFile(path []byte) bool {
	switch string(path) {
	case "password", "api.key", "api.cert", "api.print", "api.on", "ssh.key", "ssh.print", "ssh.on", "ssh.mode", "web.key", "web.cert", "web.print", "web.mode",
		"keyboard", WifiKey, "crash.log", "crash.stop", ".files", "cloud.id", "hostname":
		return true
	}
	return false
}

// HostIO acts on one path during a single kernel call. File transfers
// never leave a draft open while waiting for a client.
func (v *Volume) HostIO(op uint64, path []byte, offset uint64, data []byte, now uint64) (int, Result) {
	switch op {
	case HostSpace:
		if len(data) != 32 && len(data) != 40 {
			return 0, BadData
		}
		if len(path) != 0 {
			if _, err := v.Stat(path); err != OK {
				return 0, err
			}
		}
		free := v.FreeBytes() / BlockSize
		var used, files uint64
		for i := range v.slots() {
			if n := v.node(i); n.named() {
				used += uint64(n.blocks())
				files++
			}
		}
		put64(data, free+used)
		put64(data[8:], free)
		put64(data[16:], uint64(v.slots()))
		put64(data[24:], uint64(v.slots())-files)
		if len(data) == 40 {
			put64(data[32:], MaxName)
		}
		return len(data), OK
	case HostPut, HostCreate:
		if err := v.CreateFile(path, 0644, now, op == HostCreate); err != OK {
			return 0, err
		}
		if err := v.Append(data); err != OK {
			v.Abort()
			return 0, err
		}
		return len(data), v.Commit()
	case HostMkdir:
		return 0, v.CreateDirectory(path, 0755, now)
	}
	f, err := v.Stat(path)
	if err != OK {
		return 0, err
	}
	if op == HostUnlink || op == HostRmdir {
		if op == HostUnlink && f.Directory {
			return 0, IsDirectory
		}
		if op == HostRmdir && !f.Directory {
			return 0, NotDirectory
		}
		return 0, v.Remove(path)
	}
	switch op {
	case HostRead:
		return v.ReadBytes(f.Number, offset, data)
	case HostWrite, HostAppend:
		if op == HostAppend {
			offset = f.Size
		}
		if offset > ^uint64(0)-uint64(len(data)) || offset > f.Size+HostPutLimit {
			return 0, TooLarge
		}
		end := max(f.Size, offset+uint64(len(data)))
		return len(data), v.Rewrite(f.Number, offset, data, end, now)
	case HostResize:
		if offset > f.Size+HostPutLimit {
			return 0, TooLarge
		}
		return 0, v.Rewrite(f.Number, 0, nil, offset, now)
	case HostAttrs:
		if len(data) != 8 {
			return 0, BadData
		}
		return 0, v.SetAttributes(f.Number, offset&0777, u64(data))
	}
	return 0, BadData
}

// ReplaceFile is the save-via-temporary-file operation used by SFTP
// editors and host shares. A WFS2 commit covers only one table sector.
// Write the new destination before removing the temporary name so that
// even a power loss between the commits leaves a complete destination.
// This requires enough free blocks for a copy when the target exists.
func (v *Volume) ReplaceFile(from, to []byte) Result {
	if err := v.Rename(from, to); err != Exists {
		return err
	}
	source, err := v.Stat(from)
	if err != OK {
		return err
	}
	dest, err := v.Stat(to)
	if err != OK || dest.Number == source.Number {
		return err
	}
	if dest.Directory {
		return IsDirectory
	}
	if source.Directory {
		return NotDirectory
	}
	mode, modified := v.Attributes(source.Number)
	if err := v.CreateFile(to, mode, modified, false); err != OK {
		return err
	}
	// Append advances the volume revision. The source node itself is
	// stable because an active draft excludes other changes.
	src := v.node(source.Number - 1)
	var at cursor
	for offset := uint64(0); offset < source.Size; offset += MaxSize {
		n := int(min(source.Size-offset, MaxSize))
		if err = v.load(src, &at, offset, v.data[:round(n)]); err == OK {
			err = v.Append(v.data[:n])
		}
		if err != OK {
			v.Abort()
			return err
		}
	}
	if v.draft.sum != src.sum() {
		v.Abort()
		return BadData
	}
	if err := v.Commit(); err != OK {
		return err
	}
	v.invalidateNode(dest.Number)
	return v.Remove(from)
}
