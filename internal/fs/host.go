package fs

// File operations of the management service, on the ordinary WFS2 files
// of a prepared disk. Block volumes have a separate interface.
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
)

// HostPath includes the /mnt/DEVICE/ prefix and room for the final NUL.
const HostPath = (MaxName+1)*(MaxDepth+1) + 64
const HostPutLimit = 16 << 20 // one atomic upload
const HostDir = 040000

// HostEntry has the same layout in the kernel and the management service.
type HostEntry struct {
	Size, Modified, Mode uint64
	Name                 [MaxName]byte
}

func (e *HostEntry) Directory(name []byte) {
	*e = HostEntry{Mode: HostDir | 0755}
	copy(e.Name[:], name)
}

func (v *Volume) Describe(e *HostEntry, f Info) {
	*e = HostEntry{Size: f.Size}
	e.Mode, e.Modified = v.Attributes(f.Number)
	if f.Directory {
		e.Mode |= HostDir
	}
	copy(e.Name[:], f.Name)
}

// ManagementFile keeps the host's own credentials and settings out of file
// transfers and Compose. These names are reserved only at the root.
func ManagementFile(path []byte) bool {
	switch string(path) {
	case "password", "api.key", "api.cert", "api.print", "api.on", "ssh.key", "ssh.print", "ssh.on",
		"keyboard", "crash.log", "crash.stop", ".files":
		return true
	}
	return false
}

// HostIO acts on one path during a single kernel call. File transfers
// never leave a draft open while waiting for a client.
func (v *Volume) HostIO(op uint64, path []byte, offset uint64, data []byte, now uint64) (int, Result) {
	switch op {
	case HostSpace:
		if len(data) != 32 {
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
		return 0, v.MakeDirectory(path)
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
