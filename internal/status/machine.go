package status

import "fmt"

// Machine describes the host independently of the running workloads.
type Machine struct {
	Name       string   `json:"name"`
	Arch       string   `json:"arch"`
	Built      uint64   `json:"built"` // seconds since 1970
	Uptime     uint64   `json:"uptime_s"`
	CPUs       int      `json:"cpus"`
	Memory     uint64   `json:"memory_bytes"`
	MemoryFree uint64   `json:"memory_free_bytes"`
	Bundled    []string `json:"bundled_guests,omitempty"`
	Clock      Clock    `json:"clock"`
	Network    Network  `json:"network"`
	Health     *Health  `json:"health,omitempty"` // of a Raspberry Pi
	Drives     []Drive  `json:"drives"`
	// CrashRow is how many crashes there were one right after the other, and
	// Held that guests did not start by themselves because of them.
	CrashRow int   `json:"crash_row"`
	Held     bool  `json:"guests_held"`
	CrashLog int64 `json:"crash_log_bytes"`
	Watchdog bool  `json:"watchdog"`
	Stopped  bool  `json:"stays_after_crash"` // by the file crash.stop
}

// Health is what a Raspberry Pi knows about its temperature and power supply.
type Health struct {
	Measured bool   `json:"measured"`
	Milli    uint64 `json:"milli"`   // thousandths of a degree Celsius
	Slow     bool   `json:"slow"`    // the firmware holds the CPU back
	Watched  bool   `json:"watched"` // the firmware answers
	Fan      *struct {
		Found   bool   `json:"found"` // it has turned
		Percent int    `json:"percent"`
		RPM     uint64 `json:"rpm"`
	} `json:"fan,omitempty"`
	Warnings []struct {
		Problem string `json:"problem"`
		Advice  string `json:"advice"`
		Now     bool   `json:"now"`
		Ago     uint64 `json:"ago_s"`
	} `json:"warnings"` // since the start
}

type Clock struct {
	Time      int64  `json:"time"`     // seconds since 1970
	Source    string `json:"source"`   // server, machine or build
	Server    string `json:"server"`   // asked last
	SyncedAgo uint64 `json:"synced_s"` // seconds since the last good answer
	Problem   string `json:"problem,omitempty"`
}

type Network struct {
	Name     string `json:"name"` // of the controller, empty without one
	MAC      string `json:"mac"`
	Address  string `json:"address"`
	Bits     int    `json:"bits"`
	Gateway  string `json:"gateway"`
	DNS      string `json:"dns"`
	Received uint64 `json:"received"` // frames
	Sent     uint64 `json:"sent"`
	Dropped  uint64 `json:"dropped"`
}

func (m *machineState) host() Machine {
	out := Machine{
		Name: m.Name, Arch: m.Arch, Built: m.Built, Uptime: m.Uptime, CPUs: m.CPUs,
		Memory: m.Memory, MemoryFree: m.MemoryFree, Bundled: m.Bundled, Health: m.Health, Drives: m.Drives,
		CrashRow: m.Recovery.Row, Held: m.Recovery.Held, CrashLog: m.Recovery.Log,
		Watchdog: m.Recovery.Watchdog, Stopped: m.Recovery.Stopped,
	}
	c, n := &m.Clock, &m.Network
	out.Clock = Clock{Time: c.Time, Source: "machine", Server: c.Server, SyncedAgo: c.SyncedAgo, Problem: c.Problem}
	if out.Clock.Server == "" {
		out.Clock.Server = address(c.ServerAddress).String()
	}
	if c.Synced {
		out.Clock.Source = "server"
	} else if c.Guessed {
		out.Clock.Source = "build"
	}
	out.Network = Network{
		Name: n.Name, MAC: n.mac(), Address: address(n.Address).String(), Bits: n.bits(), Gateway: address(n.Gateway).String(), DNS: address(n.DNS).String(),
		Received: n.Received, Sent: n.Sent, Dropped: n.Dropped,
	}
	return out
}

func (m Machine) String() string {
	return fmt.Sprintf("%s (%s), %d CPUs, %d MiB free of %d MiB, up %d s\n%s  %s  %s\n",
		m.Name, m.Arch, m.CPUs, m.MemoryFree>>20, m.Memory>>20, m.Uptime, m.Network.Name, m.Network.MAC, m.Network.Address)
}
