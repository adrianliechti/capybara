package guest

const (
	MountRoot     = "/mnt/"
	ByUUID        = "by-uuid/"
	VolumeDir     = ".volumes/"
	MaxVolumePath = len(MountRoot) + len(ByUUID) + 36 + 1 + len(VolumeDir) + 32
)

// SplitMount separates an absolute path into a disk selector (/, a label
// or by-uuid/UUID) and a path relative to that disk. Reserve the entire
// /mnt subtree even when a disk is absent. A nil selector is never a disk.
func SplitMount(path []byte) (disk, rest []byte) {
	if len(path) == 0 || path[0] != '/' || len(path) > 1 && path[1] == '/' || string(path) == "/mnt" {
		return nil, nil
	}
	if len(path) < len(MountRoot) || string(path[:len(MountRoot)]) != MountRoot {
		return path[:1], path[1:]
	}
	path = path[len(MountRoot):]
	disk, rest = cut(path, '/')
	if string(disk) == "by-uuid" {
		id, left := cut(rest, '/')
		if !mountID(id) {
			return nil, nil
		}
		return path[:len(ByUUID)+len(id)], left
	}
	if !nameOK(disk, 32) || string(disk) == "main" {
		return nil, nil
	}
	return disk, rest
}

// Thin block volumes have a separate namespace. A simple name refers to
// the main disk. A path without .volumes/ identifies ordinary host files.
func SplitVolume(path []byte) (disk, name []byte) {
	if len(path) != 0 && path[0] == '/' {
		disk, path = SplitMount(path)
		if len(path) <= len(VolumeDir) || string(path[:len(VolumeDir)]) != VolumeDir {
			return nil, nil
		}
		path = path[len(VolumeDir):]
		if string(disk) == "/" {
			disk = nil // /.volumes/db and db select the same volume
		}
	}
	if !nameOK(path, 32) || string(path) == ".files" || len(disk) == 0 && WholeDisk(path) != 0 {
		return nil, nil
	}
	return disk, path
}

func VolumeName(name []byte) bool {
	_, vol := SplitVolume(name)
	return vol != nil
}

// BindSource identifies an ordinary file or directory. A disk root and
// its reserved block-volume namespace can never be exposed by a bind.
func BindSource(src []byte) bool {
	var path []byte
	switch {
	case string(src) == ".":
		return true // the launcher must be inside a project directory
	case len(src) > 2 && string(src[:2]) == "./":
		path = src[2:]
	case USBRoute(src) != nil:
		return false
	default:
		_, path = SplitMount(src)
	}
	if len(path) == 0 {
		return false
	}
	for path != nil {
		var part []byte
		part, path = cut(path, '/')
		if !nameOK(part, 48) || string(part) == ".volumes" {
			return false
		}
	}
	return true
}

// USBPath identifies the physical controller and chain of ports, even on
// unformatted media. The device in that socket can change. Prepared disks
// are identified independently by their filesystem UUID.
const USBPath = "/dev/disk/by-path/usb-"

func USBRoute(name []byte) []byte {
	if len(name) <= len(USBPath) || string(name[:len(USBPath)]) != USBPath {
		return nil
	}
	route := name[len(USBPath):]
	start, part, number := 0, 0, 0
	for i, ch := range route {
		if ch >= '0' && ch <= '9' {
			if ch == '0' && start == i {
				return nil
			}
			number = number*10 + int(ch-'0')
			if number > 255 {
				return nil
			}
			continue
		}
		if number == 0 || part >= 8 || part == 0 && ch != '-' || part != 0 && ch != '.' {
			return nil
		}
		start, part, number = i+1, part+1, 0
	}
	if part == 0 || number == 0 {
		return nil
	}
	return route
}

// exFAT and NTFS use printable volume serial numbers. WFS2, ext4 and
// APFS use UUIDs. Keep the selector canonical across all path users.
func mountID(id []byte) bool {
	if len(id) != 36 && len(id) != 16 && len(id) != 9 {
		return false
	}
	for i, b := range id {
		if len(id) == 9 && i == 4 || len(id) == 36 && (i == 8 || i == 13 || i == 18 || i == 23) {
			if b != '-' {
				return false
			}
		} else if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F') {
			return false
		}
	}
	return true
}
