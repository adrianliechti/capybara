//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/facts"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/recovery"
)

// What the shell tells people, the management service gets as JSON. State in
// internal/status/state.go has the same names. Addresses and times are numbers.
const (
	stateMachine = 0 // with its guests
	stateVolumes = 1

	// Leave some guests out rather than cut the answer off.
	stateFull = 48 << 10
)

// describe answers controlState.
func (p *process) describe(what, output, size uint64) uint64 {
	w := facts.Writer{Put: put}
	capture.active, capture.size = true, 0
	w.Open("", '{')
	switch what {
	case stateMachine:
		describeMachine(&w)
		describeGuests(&w)
	case stateVolumes:
		w.Open("disks", '[')
		store.describe(&w, nil)
		for i := range units {
			if u := &units[i]; u.usable() && u.volume.Mounted() {
				var selector [fs.MaxName]byte
				if n := u.mountSelector(selector[:]); n > 0 {
					u.store.describe(&w, selector[:n])
				}
			}
		}
		w.Close(']')
	}
	w.Close('}')
	capture.active = false
	return p.answer(output, size)
}

func describeMachine(w *facts.Writer) {
	now := system.nanoseconds(counter())
	w.Text("name", machineName())
	w.Text("arch", archName)
	if hasHostShell() {
		w.Text("host_build", version)
		w.Number("host_memory_gib", hdmi.memory)
		w.Number("host_mhz", hdmi.mhz)
	}
	w.Number("built", timeClient.Built)
	w.Number("uptime", now/1e9-startedAt)
	w.Number("cpus", uint64(cpuCount))
	w.Number("memory", frames.Total())
	w.Number("memory_free", frames.Free())
	w.Open("bundled", '[')
	for _, name := range console.Guests {
		if name != "" {
			w.Text("", name)
		}
	}
	w.Close(']')

	w.Open("clock", '{')
	w.Number("time", (now+system.wall)/1e9)
	w.Flag("synced", corrected != 0)
	if corrected != 0 {
		w.Number("synced_ago", (now-corrected)/1e9)
	}
	w.Flag("guessed", clockless && corrected == 0)
	w.Bytes("server", timeClient.Name())
	w.Number("server_address", uint64(timeClient.Server.IP))
	w.Text("problem", timeClient.Problem)
	w.Close('}')

	w.Open("network", '{')
	if link != nil {
		w.Text("name", nicName())
	}
	describeAddress(w, &network)
	w.Number("dns", uint64(network.DNS))
	w.Number("received", network.Received)
	w.Number("sent", network.Sent)
	w.Number("dropped", network.Dropped)
	w.Close('}')

	w.Open("firmware", '{')
	w.Bytes("vendor", nameOf64(&firmware.vendor))
	w.Bytes("serial", nameOf64(&firmware.serial))
	w.Close('}')

	w.Open("recovery", '{')
	w.Number("row", uint64(crashRow))
	w.Flag("held", crashRow >= recovery.MaxRow)
	w.Flag("watchdog", watchdog.on)
	w.Flag("stopped", stopped)
	log, _ := volume.Stat([]byte(crashLog))
	w.Number("log", log.Size)
	w.Close('}')

	w.Open("keyboard", '{')
	// A virtual machine always has a PS/2 keyboard, even if nobody is there.
	w.Flag("ports", usbReady && !devices.PS2.Found)
	w.Flag("found", devices.Keyboard != nil || devices.PS2.Presses != 0)
	if layout, err := volume.Read([]byte(keyboardFile)); err == fs.OK {
		w.Bytes("layout", layout)
	}
	w.Close('}')

	w.Open("wifi", '{')
	describeWifi(w)
	w.Close('}')

	describeHealth(w)

	w.Open("drives", '[')
	describeDrives(w)
	w.Close(']')
}

func describeAddress(w *facts.Writer, s *netstack.Stack) {
	mac := uint64(0)
	for _, b := range s.MAC {
		mac = mac<<8 | uint64(b)
	}
	w.Number("mac", mac)
	w.Number("address", uint64(s.Address))
	w.Number("mask", uint64(s.Mask))
	w.Number("gateway", uint64(s.Gateway))
	w.Flag("conflict", s.Conflict != netstack.MAC{})
}

func describeMount(w *facts.Writer, s *volumeStore) {
	if s.unit != nil && s.unit.reserved {
		return
	}
	key, id := s.key(false), s.key(true)
	describeSelectors(w, key, id, lookupMount(key, false) == s, lookupMount(id, true) == s)
}

func describeSelectors(w *facts.Writer, key, id []byte, named, unique bool) {
	var path [len(guest.MountRoot) + fs.MaxLabel]byte
	if named {
		w.Bytes("mount", mountPoint(key, path[:]))
	} else if len(key) != 0 {
		w.Bytes("mount_conflict", mountPoint(key, path[:]))
	}
	if len(id) != 0 {
		w.Bytes("uuid", id)
		w.Flag("duplicate_uuid", !unique)
	}
}

func (u *unit) describeMedia(w *facts.Writer) {
	w.Open("filesystems", '[')
	for _, m := range u.media {
		if m == nil {
			break
		}
		w.Open("", '{')
		w.Text("system", m.System())
		w.Number("first_sector", m.Part().First)
		w.Number("bytes", m.Part().Sectors*512)
		w.Flag("read_only", m.ReadOnly())
		w.Flag("damaged", m.Damaged())
		key, id := m.key(false), m.ID()
		describeSelectors(w, key, id, lookupExternal(key, false) == m, lookupExternal(id, true) == m)
		w.Close('}')
	}
	w.Close(']')
}

func describeDrives(w *facts.Writer) {
	for i := 0; ; i++ {
		name, d := fixedDrive(i)
		if name == "" {
			break
		}
		if d.Sectors() == 0 {
			continue
		}
		w.Open("", '{')
		w.Text("name", name)
		w.Number("bytes", d.Sectors()*512)
		w.Flag("main", d == drives.Device && volume.Mounted())
		w.Flag("next", d == prepared)
		if d == drives.Device && volume.Mounted() {
			describeMount(w, store)
		}
		w.Close('}')
	}
	for i := range units {
		u := &units[i]
		if u.Device == nil {
			continue
		}
		w.Open("", '{')
		w.Bytes("name", u.name())
		w.Bytes("model", u.disk.Model())
		if u.routeSize != 0 {
			w.Bytes("usb_port", u.route[len(guest.USBPath):u.routeSize])
			w.Bytes("device_path", u.route[:u.routeSize])
		}
		switch {
		case u.disk.Gone():
			w.Text("problem", "it was pulled out")
		case u.disk.Problem() != "":
			w.Text("problem", u.disk.Problem())
		case !u.ready:
			w.Text("problem", "it is not ready, or has no card")
		default:
			w.Number("bytes", u.Sectors()*512)
			w.Flag("main", u.main)
			w.Flag("own", u.volume.Mounted())
			if u.main {
				describeMount(w, store)
			} else if u.volume.Mounted() {
				describeMount(w, &u.store)
			} else if !u.reserved && u.media[0] != nil {
				u.describeMedia(w)
			}
		}
		if p := u.user(); p != nil {
			w.Bytes("user", nameOf(&p.name))
		}
		w.Close('}')
	}
}

func describeGuests(w *facts.Writer) {
	w.Open("processes", '[')
	for i, p := range processes {
		if p == nil {
			continue
		}
		w.Open("", '{')
		w.Number("id", uint64(i+1))
		w.Bytes("name", nameOf(&p.name))
		service := p.admin || p.hostShell() || p == export.worker
		w.Flag("service", service)
		if !service {
			w.Bytes("guest", p.config.Kind)
			w.Bytes("run", p.config.Run)
			w.Bytes("image", p.config.Image)
			w.Flag("hypervisor", p.config.Hypervisor)
			w.Flag("child", p.parent != 0 || p.config.Project.Exec != nil) // a part of another one
		}
		w.Number("ran", p.ran/(p.hz/1000))
		w.Number("uptime", (counter()-p.started)/p.hz)
		w.Number("memory", p.used)
		w.Number("output", p.logged)
		w.Number("cpus", uint64(p.cpuTotal()))
		if p.network != &network {
			w.Open("network", '{')
			describeAddress(w, p.network)
			w.Close('}')
		}
		if p.config.ForwardCount > 0 {
			w.Open("ports", '[')
			for _, f := range p.config.Forwards[:p.config.ForwardCount] {
				w.Open("", '{')
				w.Number("ip", uint64(f.IP))
				w.Number("host", uint64(f.Host))
				w.Number("guest", uint64(f.Guest))
				w.Flag("udp", f.UDP)
				if f.Service != 0 {
					w.Bytes("service", p.config.Args[f.Service-1])
				}
				w.Close('}')
			}
			w.Close(']')
		}
		if p.config.Project.Action != nil && string(p.config.Run) == "compose" {
			w.Open("services", '[')
			for i, name := range p.config.Args[:p.config.ArgCount] {
				w.Open("", '{')
				w.Bytes("name", name)
				w.Text("state", guest.Stage(p.stage[i]))
				w.Close('}')
			}
			w.Close(']')
		}
		p.history.describe(w)
		w.Close('}')
	}
	w.Close(']')
	w.Open("waiting", '[') // to start again
	for i := range revivals {
		if r := &revivals[i]; r.name[0] != 0 {
			w.Open("", '{')
			w.Bytes("name", nameOf(&r.name))
			w.Number("in", (r.at-min(r.at, counter())+frequency()-1)/frequency())
			r.history.describe(w)
			w.Close('}')
		}
	}
	w.Close(']')
	w.Open("logs", '[') // of guests that ended
	for i := range remote.ended {
		if e := &remote.ended[i]; e.name[0] != 0 && e.logged != 0 {
			w.Bytes("", nameOf(&e.name))
		}
	}
	w.Close(']')
	w.Open("files", '[')
	_, slots, _ := volume.Usage()
	for i := range slots {
		f, ok := volume.Root(i)
		n := len(f.Name) - len(guest.Suffix)
		if !ok || f.Directory || n <= 0 || string(f.Name[n:]) != guest.Suffix || capture.size > stateFull {
			continue
		}
		w.Open("", '{')
		w.Bytes("name", f.Name[:n])
		w.Close('}')
	}
	w.Close(']')
}

func (h *history) describe(w *facts.Writer) {
	w.Number("restarts", h.times)
	if h.times != 0 || h.last != 0 {
		w.Open("last", '"')
		printEnd(h.last)
		w.Close('"')
	}
}

// describe writes the volumes of a disk, whose name is nil for the main one.
func (s *volumeStore) describe(w *facts.Writer, disk []byte) {
	if s.files == nil || !s.files.Mounted() {
		return
	}
	s.Lock()
	w.Open("", '{')
	w.Bytes("disk", disk)
	describeMount(w, s)
	w.Flag("volumes_ready", s.Mounted())
	w.Flag("read_only", s.files.ReadOnly())
	w.Flag("damaged", s.files.Damaged())
	w.Number("total", s.Total())
	w.Number("free", s.Free())
	w.Open("volumes", '[')
	var alone [fs.MaxVolumes]uint64
	if s.Mounted() {
		s.Alone(&alone)
	}
	files := uint64(0)
	for i := range fs.MaxVolumes {
		name, kind, size, used := s.Volume(i)
		if name == nil {
			continue
		}
		if kind == fs.FilesVolume {
			files = used
			continue
		}
		w.Open("", '{')
		w.Bytes("name", name)
		w.Flag("image", kind == fs.ImageVolume)
		w.Number("size", size)
		w.Number("used", used)
		w.Number("shared", used-alone[i])
		p, _ := s.holder(i)
		if p == nil {
			p = s.reserved(name, nil)
		}
		if p != nil {
			w.Bytes("user", nameOf(&p.name))
		}
		w.Close('}')
	}
	w.Close(']')
	w.Number("files", files)
	w.Close('}')
	s.Unlock()
}
