package api

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/guest"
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

func (a address) MarshalText() ([]byte, error) { return []byte(a.String()), nil }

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
	Processes []struct {
		endState
		ID          int
		Name        string
		Service     bool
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
	Waiting []struct {
		endState
		Name string
		In   uint64
	}
	Logs  []string
	Files []fileState
}

type fileState struct {
	Name string
	Size int
	Sum  uint32
}

type Drive struct {
	DevicePath    string `json:"device_path,omitempty"`
	USBPort       string `json:"usb_port,omitempty"`
	Mount         string `json:"mount,omitempty"`
	MountConflict string `json:"mount_conflict,omitempty"`
	UUID          string `json:"uuid,omitempty"`
	DuplicateUUID bool   `json:"duplicate_uuid,omitempty"`
	Name          string `json:"name"`
	Model         string `json:"model,omitempty"`
	Bytes         uint64 `json:"bytes,omitempty"`
	Main          bool   `json:"main"`           // Capybara's disk
	Own           bool   `json:"own"`            // it has files and volumes of Capybara
	Next          bool   `json:"next,omitempty"` // Capybara's disk from the next start on
	User          string `json:"user,omitempty"` // the guest that has it or a volume of it
	Problem       string `json:"problem,omitempty"`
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

// recent keeps an answer of the kernel for a moment, so that many clients ask it
// no more often than one.
type recent[T any] struct {
	at    time.Time
	value *T
}

const freshFor = 500 * time.Millisecond

func ask[T any](s *Service, what int, r *recent[T]) (*T, error) {
	if r.value != nil && time.Since(r.at) < freshFor {
		return r.value, nil
	}
	b, err := s.sys.State(what)
	if err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(b, v); err != nil {
		return nil, fmt.Errorf("the kernel's answer is not valid: %w", err)
	}
	r.at, r.value = time.Now(), v
	return v, nil
}

func (s *Service) machine() (*machineState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ask(s, stateMachine, &s.machineNow)
}

func (s *Service) volumes() (*volumesState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ask(s, stateVolumes, &s.volumesNow)
}

// changed has the next request see what this one did.
func (s *Service) changed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.machineNow.value, s.volumesNow.value = nil, nil
}

// settings returns the text of NAME.vm. It reads the file only if it changed.
func (s *Service) settings(f fileState) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.files[f.Name]; ok && old.fileState == f {
		return old.text, nil
	}
	if f.Size > guest.MaxConfig {
		return "", fmt.Errorf("the file %s%s is too long", f.Name, guest.Suffix)
	}
	text, err := s.sys.Run("cat " + f.Name + guest.Suffix)
	if err != nil {
		return "", err
	}
	if len(text) < f.Size || strings.HasPrefix(text, "error: ") {
		return "", fmt.Errorf("cannot read %s%s: %s", f.Name, guest.Suffix, strings.TrimSpace(text))
	}
	if len(s.files) > 200 {
		clear(s.files)
	}
	s.files[f.Name] = configFile{f, text[:f.Size]}
	return text[:f.Size], nil
}

type configFile struct {
	fileState
	text string
}
