//go:build baremetal && piwifi

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/facts"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/usb"
	"github.com/adrianliechti/capybara/internal/wifi"
	"github.com/adrianliechti/capybara/internal/wifi/rtl8188"
)

// A USB adapter for Wi-Fi takes the place of the Ethernet controller of a
// Raspberry Pi while that has no cable. It uses the same address, so that the
// router sees one machine. CPU 0 does all that needs the adapter, without the
// kernel's lock. Others only leave frames and wishes.

const (
	wifiQueue = 64
	wifiCable = 5 // seconds without a cable, before Wi-Fi begins
)

type wifiFrame struct {
	size int
	data [14 + netstack.MTU]byte
}

type wifiMemory struct {
	driver  rtl8188.Driver
	station wifi.Station
	queue   [wifiQueue]wifiFrame
}

var _ [blockSize - unsafe.Sizeof(wifiMemory{})]byte

// adapter is the rtl8188.Bus.
type adapter struct{ usb.Radio }

func (*adapter) Wait(us uint32)  { delayUS(us) }
func (*adapter) Random(b []byte) { randomBytes(b) }

var wifiBus adapter

type radioState struct {
	memory     *wifiMemory // while the adapter is connected
	ready      bool
	problem    string
	carries    bool // frames of the machine, rather than the cable
	head, tail uint32
	wired      uint64 // when the cable was last seen
	tcpBudget  int    // TCP budget of the Ethernet receive ring

	loaded  bool // the file
	saved   wifi.Profile
	look    bool // an explicit scan
	found   [wifi.MaxNetworks]wifi.Network
	count   int
	state   wifi.State
	failure string
	signal  int8
	tries   int
	next    uint64
}

var radio radioState

func enableWifi() { devices.MatchRadio = rtl8188.Supported }

func wifiCarries() bool { return radio.carries }

// sendWifi leaves a frame for CPU 0.
func sendWifi(frame []byte) bool {
	w := &radio
	if w.state != wifi.Up || w.tail-w.head == wifiQueue ||
		len(frame) < 14 || len(frame) > etherLargest || netstack.MAC(frame[6:]) != network.MAC {
		return false
	}
	f := &w.memory.queue[w.tail%wifiQueue]
	f.size = copy(f.data[:], frame)
	w.tail++
	return true
}

// pollWifi runs on CPU 0, with the kernel's lock.
func pollWifi(now uint64, deadline *uint64) {
	w := &radio
	if link == nil {
		return
	}
	if w.wired == 0 || cable.up {
		w.wired = now
	}
	if w.memory != nil && wifiBus.Gone() {
		wifiBus.Close()
		w.stopCarrying()
		at := uint64(uintptr(unsafe.Pointer(w.memory)) - directMap)
		clear(physicalMemory(at, uint64(unsafe.Sizeof(wifiMemory{}))))
		frames.ReleaseBlock(at)
		*w = radioState{wired: w.wired}
	}
	if w.memory == nil {
		d := devices.NextRadio()
		if d == nil {
			return
		}
		memory := frames.Block()
		if memory == 0 {
			return
		}
		w.memory = (*wifiMemory)(unsafe.Pointer(direct(uintptr(memory))))
		wifiBus.Open(d)
	}
	if !w.loaded && volume.Mounted() {
		w.loaded = true
		if line, err := volume.Read(hostBytes(fs.WifiKey)); err == fs.OK {
			w.saved, _ = wifi.ParseProfile(line)
		}
	}
	if !w.ready {
		if w.tries < 3 && now >= w.next {
			w.start()
		}
		return
	}
	var target wifi.Profile
	if !cable.up && now-w.wired >= wifiCable*frequency() {
		target = w.saved
	}
	if w.state != wifi.Idle || len(target.Name()) != 0 || w.look || w.memory.station.WantsNetwork() {
		w.serve(target)
		*deadline = min(*deadline, now+frequency()/1000)
	}
}

func (w *radioState) start() {
	m, mac := w.memory, network.MAC
	w.tries++
	letGo()
	ok := m.driver.Start(&wifiBus)
	if ok && !m.driver.SetMAC(mac) {
		ok = false
		m.driver.Failure = "cannot set the Wi-Fi adapter address"
	}
	if ok {
		m.station.Init(&m.driver, mac)
	}
	takeBack()
	w.problem = m.driver.Failure
	w.next = counter() + frequency()
	w.ready = ok
}

func (w *radioState) serve(target wifi.Profile) {
	s := &w.memory.station
	// Keep the queue indices under the kernel lock. Other CPUs can append
	// frames while the radio is busy, but cannot reuse this batch yet.
	head, tail, scan := w.head, w.tail, w.look
	received := false
	letGo()
	ms := uint32(milliseconds())
	s.Configure(target, scan, ms)
	s.Tick(ms)
	for range 32 {
		frame, signal := w.memory.driver.Receive()
		if frame == nil {
			break
		}
		if packet := s.Receive(frame, signal, ms); packet != nil {
			takeBack()
			if w.carries {
				lan.Input(packet)
				received = true
			}
			letGo()
		}
	}
	for ; head != tail && s.State == wifi.Up; head++ {
		f := &w.memory.queue[head%wifiQueue]
		s.Send(f.data[:f.size])
	}
	takeBack()
	w.head = tail
	w.look = false
	if s.State != wifi.Scanning && w.state == wifi.Scanning {
		w.count, w.found = s.Count, s.Networks
	}
	w.state, w.failure, w.signal = s.State, s.Failure, s.Network().Signal
	if w.state != wifi.Up || cable.up {
		w.stopCarrying()
	} else if !w.carries {
		w.carries = true
		w.tcpBudget, lan.LocalTCPBudget = lan.LocalTCPBudget, 0
		w.renew()
	}
	if received || lan.Waiting() {
		handOut(thisCPU())
	}
}

func (w *radioState) stopCarrying() {
	if w.carries {
		w.carries = false
		w.head = w.tail
		lan.LocalTCPBudget = w.tcpBudget
		w.renew()
	}
}

// renew asks for an address on the other network.
func (w *radioState) renew() {
	network.StartDHCP(&lan, network.MAC, randomSeed(), milliseconds())
}

var wifiStates = [...]string{"idle", "scanning", "joining", "joining", "joining", "up"}

func (w *radioState) problemText() string {
	if w.problem != "" {
		return w.problem
	}
	return w.failure
}

func describeWifi(w *facts.Writer) {
	r := &radio
	w.Flag("found", r.memory != nil)
	w.Flag("ready", r.ready)
	w.Flag("wired", link != nil && cable.up)
	w.Flag("carries", r.carries)
	w.Flag("scanning", r.look || r.state == wifi.Scanning)
	w.Text("state", wifiStates[r.state])
	w.Text("problem", r.problemText())
	if len(r.saved.Name()) > 0 {
		describeHex(w, "saved", r.saved.Name())
	}
	w.Open("networks", '[')
	for i := range r.found[:r.count] {
		n := &r.found[i]
		w.Open("", '{')
		describeHex(w, "name", n.Name())
		w.Number("loss", uint64(-int(n.Signal))) // dBm
		w.Number("channel", uint64(n.Channel))
		w.Flag("open", n.Security == wifi.Open)
		w.Flag("supported", n.Security != wifi.Unsupported)
		w.Close('}')
	}
	w.Close(']')
}

func describeHex(w *facts.Writer, field string, b []byte) {
	const digits = "0123456789abcdef"
	var text [2 * wifi.MaxName]byte
	for i, ch := range b {
		text[2*i], text[2*i+1] = digits[ch>>4], digits[ch&15]
	}
	w.Bytes(field, text[:2*len(b)])
}

func printWifi() {
	w := &radio
	switch {
	case w.memory == nil:
		printText("There is no Wi-Fi adapter. It has to be an Edimax EW-7811Un or another with the\nchip RTL8188CU.\n")
		return
	case !w.ready:
		printText("The Wi-Fi adapter does not work")
		if w.problem != "" {
			printText(": ")
			printText(w.problem)
		}
		printText(".\n")
		return
	case len(w.saved.Name()) == 0:
		printText("Wi-Fi is ready. Choose a network with wifi join.\n")
		return
	}
	wifi.PrintName(w.saved.Name(), put)
	switch {
	case w.state == wifi.Up:
		printText("  connected, ")
		printSignal(w.signal)
	case cable.up:
		printText("  waits, as there is a network cable")
	case w.failure != "":
		printText("  ")
		printText(w.failure)
	default:
		printText("  ")
		printText(wifiStates[w.state])
	}
	put('\n')
}

func printSignal(dBm int8) {
	put('-')
	printNumber(uint64(-int(dBm)))
	printText(" dBm")
}

func printNetworks() {
	w := &radio
	for i := range w.found[:w.count] {
		n := &w.found[i]
		printSignal(n.Signal)
		printText("  channel ")
		if n.Channel < 10 {
			put(' ')
		}
		printNumber(uint64(n.Channel))
		switch n.Security {
		case wifi.Open:
			printText("  open  ")
		case wifi.Unsupported:
			printText("  other ")
		default:
			printText("  WPA2  ")
		}
		if len(n.Name()) == 0 {
			printText("(hidden)")
		}
		wifi.PrintName(n.Name(), put)
		put('\n')
	}
	if w.count == 0 {
		printText("no networks\n")
	}
}

func wifiCommand(args []byte) shell.Action {
	if !onPi() {
		commandError("Wi-Fi only works on a Raspberry Pi.\n")
		return shell.Continue
	}
	w := &radio
	op, rest := shell.Word(args)
	const usage = "usage: wifi [scan | join [NAME] | forget]\n"
	if (string(op) == "scan" || string(op) == "forget" || string(op) == "look") && len(rest) != 0 {
		commandError(usage)
		return shell.Continue
	}
	switch string(op) {
	case "":
		printWifi()
	case "scan":
		if !w.ready {
			printWifi()
			break
		}
		if capture.active {
			// A new scan could disconnect the requesting SSH session.
			printText("Last scan (run wifi scan on the local console to refresh):\n")
		} else {
			w.look = true
			for start := counter(); w.look || w.state == wifi.Scanning; {
				if counter()-start >= 6*frequency() {
					commandError("Wi-Fi scan timed out.\n")
					return shell.Continue
				}
				step()
			}
			if !w.ready {
				printWifi()
				break
			}
		}
		printNetworks()
	case "join":
		if capture.active {
			commandError("unavailable on this console\n")
			break
		}
		if !w.ready {
			printWifi()
			break
		}
		if !volume.Mounted() || volume.ReadOnly() {
			printError(fs.NoVolume)
			break
		}
		if len(rest) > wifi.MaxName {
			commandError("A Wi-Fi name can have up to 32 bytes.\n")
			break
		}
		var name [1 + wifi.MaxName]byte
		name[0] = '='
		n := 1 + copy(name[1:], rest)
		if p := launch([]byte("wifi"), nil, []byte("wifi"), name[:n]); p != nil {
			p.attach()
			return shell.Attached
		}
	case "set", "look": // private to the local prompts
		if caller == nil || !caller.asks {
			commandError("Use wifi join.\n")
			break
		}
		if !w.ready {
			commandError("Wi-Fi adapter unavailable.\n")
			break
		}
		if string(op) == "look" {
			w.look = true
			break
		}
		profile, ok := wifi.ParseProfile(rest)
		if !ok {
			commandError("error: the name or the password is not valid\n")
			break
		}
		if err := volume.SaveSetting(hostBytes(fs.WifiKey), rest); err != fs.OK {
			printError(err)
			break
		}
		if w.saved != profile {
			w.stopCarrying()
			w.state = wifi.Idle
		} else if !cable.up && w.state == wifi.Idle {
			w.look = true // retry now, even during a reconnect delay
		}
		w.saved, w.failure = profile, ""
	case "forget":
		if capture.active {
			commandError("unavailable on this console\n")
			break
		}
		if err := volume.Remove(hostBytes(fs.WifiKey)); err != fs.OK && err != fs.NotFound {
			printError(err)
			break
		}
		w.saved, w.failure = wifi.Profile{}, ""
		w.stopCarrying()
	default:
		commandError(usage)
	}
	return shell.Continue
}
