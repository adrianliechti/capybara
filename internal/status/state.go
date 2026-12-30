// Package status formats a fresh view of the machine for SSH and the physical console.
package status

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"

	"github.com/adrianliechti/capybara/internal/files"
)

// What the kernel describes, see kernel/state.go.
const (
	stateMachine = 0
	stateVolumes = 1
)

type address uint32

func (a address) String() string {
	if a == 0 {
		return ""
	}
	return netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, uint32(a)))).String()
}

type interfaceState struct {
	Name                    string
	MAC                     uint64
	Address, Mask, Gateway  uint32
	DNS                     uint32
	Conflict                bool
	Received, Sent, Dropped uint64
}

func (i *interfaceState) mac() string {
	b := binary.BigEndian.AppendUint64(nil, i.MAC)
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[2], b[3], b[4], b[5], b[6], b[7])
}

func (i *interfaceState) bits() int {
	n := 0
	for mask := i.Mask; mask != 0; mask <<= 1 {
		n++
	}
	return n
}

type endState struct {
	Restarts uint64
	Last     string
}

type machineState struct {
	Name, Arch    string
	Build         string `json:"host_build"`
	Bundled       []string
	Built, Uptime uint64
	CPUs          int
	Memory        uint64
	MemoryFree    uint64 `json:"memory_free"`
	Clock         struct {
		Time          int64
		Synced        bool
		SyncedAgo     uint64 `json:"synced_ago"`
		Guessed       bool
		Server        string
		ServerAddress uint32 `json:"server_address"`
		Problem       string
	}
	Network  interfaceState
	Recovery struct {
		Row                     int
		Held, Watchdog, Stopped bool
		Log                     int64
	}
	Health    *Health
	Drives    []Drive
	Processes []processState
	Waiting   []struct {
		endState
		Name string
		In   uint64
	}
	Logs  []string
	Files []fileState
}

type processState struct {
	endState
	ID          int
	Name        string
	Service     bool
	Child       bool // of a native program, or a shell in a container
	Guest, Run  string
	Image       string
	Hypervisor  bool
	Services    []ComposeService
	Ran, Uptime uint64
	Memory      uint64
	Output      uint64
	CPUs        int
	Ports       []struct {
		Service     string
		Host, Guest int
		IP          address
		UDP         bool
	}
	Network *interfaceState
}

type fileState struct {
	Name string
}

type Drive struct {
	Filesystems   []Filesystem `json:"filesystems,omitempty"`
	DevicePath    string       `json:"device_path,omitempty"`
	USBPort       string       `json:"usb_port,omitempty"`
	Mount         string       `json:"mount,omitempty"`
	MountConflict string       `json:"mount_conflict,omitempty"`
	UUID          string       `json:"uuid,omitempty"`
	DuplicateUUID bool         `json:"duplicate_uuid,omitempty"`
	Name          string       `json:"name"`
	Model         string       `json:"model,omitempty"`
	Bytes         uint64       `json:"bytes,omitempty"`
	Main          bool         `json:"main"`           // Capybara's disk
	Own           bool         `json:"own"`            // it has files and volumes of Capybara
	Next          bool         `json:"next,omitempty"` // Capybara's disk from the next start on
	User          string       `json:"user,omitempty"` // the guest that has it or a volume of it
	Problem       string       `json:"problem,omitempty"`
}

// A single device can have multiple partitions and several APFS volumes.
type Filesystem struct {
	System        string `json:"system"`
	FirstSector   uint64 `json:"first_sector"`
	Bytes         uint64 `json:"bytes"`
	ReadOnly      bool   `json:"read_only"`
	Damaged       bool   `json:"damaged"`
	Mount         string `json:"mount,omitempty"`
	MountConflict string `json:"mount_conflict,omitempty"`
	UUID          string `json:"uuid,omitempty"`
	DuplicateUUID bool   `json:"duplicate_uuid,omitempty"`
}

type volumesState struct {
	Disks []DiskVolumes
}

// DiskVolumes is a disk of Capybara with its volumes.
type DiskVolumes struct {
	Mount         string   `json:"mount,omitempty"`
	MountConflict string   `json:"mount_conflict,omitempty"`
	UUID          string   `json:"uuid,omitempty"`
	DuplicateUUID bool     `json:"duplicate_uuid,omitempty"`
	Disk          string   `json:"disk"` // mount selector, empty for the main disk
	Ready         bool     `json:"volumes_ready"`
	ReadOnly      bool     `json:"read_only"`
	Damaged       bool     `json:"damaged"`
	Total         uint64   `json:"total"`
	Free          uint64   `json:"free"`
	Files         uint64   `json:"files"` // used by large files of the shell
	Volumes       []Volume `json:"volumes"`
}

type Volume struct {
	Name   string   `json:"name"`
	Image  bool     `json:"image"` // a program that starts guests
	Size   uint64   `json:"size"`
	Used   uint64   `json:"used"`
	Shared uint64   `json:"shared"`         // the part of Used that others have too
	User   string   `json:"user,omitempty"` // the guest that has it open
	Copied bool     `json:"copied,omitempty"`
	Needed []string `json:"needed_by"` // guests whose settings name it
}

type Source struct {
	State  func(int) ([]byte, error)
	Files  files.FS
	Update func() (any, error)
}

func (s Source) read(what int, v any) error {
	b, err := s.State(what)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("cannot read machine status: %w", err)
	}
	return nil
}

// Report handles the inventory commands. The kernel supplies the raw
// snapshot, and only this user program needs a JSON decoder.
func (s Source) Report(cmd string, jsonOutput bool) (string, error) {
	var output any
	if cmd == "update" {
		v, err := s.Update()
		if err != nil {
			return "", err
		}
		output = v
	} else {
		var m machineState
		if err := s.read(stateMachine, &m); err != nil {
			return "", err
		}
		switch cmd {
		case "machine":
			if !jsonOutput {
				return m.host().String(), nil
			}
			output = m.host()
		case "guests":
			list := s.guests(&m)
			if !jsonOutput {
				return table(list), nil
			}
			output = list
		case "disk":
			output = m.Drives
		case "volume":
			disks, err := s.disks(&m)
			if err != nil {
				return "", err
			}
			output = disks
		default:
			return "", fmt.Errorf("unknown command %s", cmd)
		}
	}
	b, err := json.Marshal(output)
	if err != nil {
		return "", err
	}
	return string(b) + "\n", nil
}
