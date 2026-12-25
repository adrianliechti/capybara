package status

import (
	"slices"
	"strings"

	"github.com/adrianliechti/capybara/internal/guest"
)

func splitVolume(path string) (string, string) {
	key, name := guest.SplitVolume([]byte(path))
	return string(key), string(name)
}

// Resolve alternate UUID and mount names against this disk only. A
// duplicate UUID cannot select a disk, even when its label is unique.
func (d *DiskVolumes) selectedBy(key string) bool {
	if strings.HasPrefix(key, "by-uuid/") {
		return d.UUID != "" && !d.DuplicateUUID && key == "by-uuid/"+d.UUID
	}
	return key == d.Disk
}

func (d *DiskVolumes) matches(input, full string) bool {
	if input == full {
		return true
	}
	key, vol := splitVolume(input)
	if vol == "" {
		return false
	}
	_, name := splitVolume(full)
	if name != vol {
		return false
	}
	return d.selectedBy(key)
}

func (c *Settings) needs(d DiskVolumes, v *Volume) bool {
	match := func(name string) bool { return d.matches(name, v.Name) }
	if v.Image {
		return match(c.Image)
	}
	return match(c.Files) || slices.ContainsFunc(c.Disks, match)
}

func (s Source) disks(m *machineState) ([]DiskVolumes, error) {
	var v volumesState
	if err := s.read(stateVolumes, &v); err != nil {
		return nil, err
	}
	list := s.guests(m)
	disks := v.Disks
	for i := range disks {
		d := &disks[i]
		for j := range d.Volumes {
			o := &d.Volumes[j]
			if d.Disk != "" {
				o.Name = "/mnt/" + d.Disk + "/.volumes/" + o.Name
			}
			if o.User == "sshd" {
				o.User, o.Copied = "", true
			}
			o.Needed = []string{}
			for _, g := range list {
				if c := g.Settings; c != nil && c.needs(*d, o) {
					o.Needed = append(o.Needed, g.Name)
				}
			}
		}
		slices.SortFunc(d.Volumes, func(a, b Volume) int { return strings.Compare(a.Name, b.Name) })
	}
	return disks, nil
}
