//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The management service is a user process with a private system call. It
// gives commands to a shell of its own, and reads and writes consoles. No
// other process may use the call.
const (
	sysControl = 0x4350
	apiPort    = 8443

	controlExec     = 11 // attach to a running container through its launcher
	controlSSH      = 10 // get desired state, optionally report listener state
	controlRegistry = 9  // Timmy registry credentials for this boot
	controlProject  = 8  // launcher registers resources, then reports service state
	controlFiles    = 7  // operation, name, offset, data, length
	controlList     = 0  // records, size -> bytes
	controlRun      = 1  // line, length, output, size, optional cwd (in/out) -> bytes
	controlRead     = 2  // process, position, data, size, optional name -> bytes, position
	controlWrite    = 3  // process, data, size -> bytes
	controlState    = 4  // what, output, size -> bytes of JSON, see state.go

	sshOn    = "ssh.on"
	apiOn    = "api.on"    // the service runs, also after a reboot
	apiPrint = "api.print" // the hash of its certificate, for clients to compare
)

type guestRecord struct {
	id, ran, used, logged uint64 // ran in ms, used and logged in bytes
	address               uint64 // of its own, or zero
	name                  [48]byte
}

// endedLog keeps what a guest wrote last.
type endedLog struct {
	status byte
	slot   uint64 // process number of a temporary container, or 0
	name   [48]byte
	logged uint64
	log    [consoleOutput]byte
}

var remote *serviceMemory

type serviceMemory struct {
	logins [16]registryLogin
	output [64 << 10]byte
	ended  [16]endedLog
	next   int
}

var _ [blockSize - unsafe.Sizeof(*remote)]byte

var (
	capture struct {
		active bool
		size   int
	}
	caller      *process // whose command runs
	remoteShell shell.Shell
	remoteLine  [shell.MaxLine]byte

	powerWanted shell.Action // after powerAt, for the answer to get out
	powerAt     uint64
	apiCheck    uint64
)

func commandShell() *shell.Shell {
	if capture.active {
		return &remoteShell
	}
	return &console
}

func commandError(message string) {
	commandShell().Failed = true
	printText(message)
}

func printError(err fs.Result) {
	commandError("error: ")
	printText(err.String())
	put('\n')
}

func initRemote() {
	block := frames.Block()
	if block == 0 {
		panicText("no memory")
	}
	b := physicalMemory(block, blockSize)
	clear(b)
	remote = (*serviceMemory)(unsafe.Pointer(&b[0]))
	remoteShell = shell.Shell{FS: volume, Find: volumeOf, Mounts: listMounts, Put: put, Network: remoteNetwork, Machine: machineCommand}
}

// remoteNetwork leaves the commands that wait for an answer to the service.
func remoteNetwork(cmd, _, _ []byte) {
	if string(cmd) == "net" {
		printNetwork()
	} else {
		printText("unavailable on this console\n")
	}
}

// WFS2 has per-volume scratch pages, and a slow disk drops the kernel
// lock. Serialize filesystem and project operations with the physical
// shell and management service on CPU 0, even for multi-CPU launchers.
var pendingControl bool

func serveControl() {
	pendingControl = false
	for _, p := range processes {
		if p == nil || p.exited || p.execing {
			continue
		}
		for i := 0; i < p.threadEnd; i++ {
			t := &p.threads[i]
			if t.status != controlWait || t.running {
				continue
			}
			t.running = true
			p.activate()
			t.x[0] = t.arg
			t.result(p.control(t))
			t.status, t.running = runnable, false
			t.finishMask()
			p.deactivate()
			p.kick()
			if p.exited || p.execing {
				break
			}
		}
	}
}

func (p *process) control(t *thread) uint64 {
	x := &t.x
	if !p.admin {
		if x[0] == controlExec && p.temporary && p.config.Image == nil && !p.native() {
			return p.execSession(t)
		}
		if p.config.Project.Exec != nil {
			return unsupported
		}
		if x[0] == controlRegistry && p.config.Image == nil && !p.native() {
			return p.registry(t)
		}
		if c := thisCPU(); c.index != 0 && (x[0] == controlFiles || x[0] == controlProject && x[1] == 0) && p.config.Image == nil && (p.config.Run != nil || p.config.Project.Action != nil) {
			t.status = controlWait
			c.yield, pendingControl = true, true
			sendKick(0)
			return 0
		}
		if x[0] == controlFiles && p.config.Run != nil && p.config.Image == nil {
			return p.hostFiles(t)
		}
		if p.temporary && p.config.Project.Action != nil {
			if x[0] == controlProject {
				return p.projectControl(t)
			}
			if x[0] == controlFiles && x[1] == fs.HostRead && p.config.Run == nil {
				return p.hostFiles(t)
			}
		}
		return unsupported
	}
	switch x[0] {
	case controlSSH:
		if p.asks || x[1] > 2 {
			return invalid
		}
		if x[1] != 0 {
			p.sshReady = x[1] == 1
		}
		if _, err := volume.Stat([]byte(sshOn)); err == fs.OK {
			if x[1] == 0 && !p.sshReady {
				return 2
			}
			return 1
		}
		return 0
	case controlFiles:
		return p.hostFiles(t)
	case controlList:
		return p.listGuests(x[1], x[2])
	case controlRun:
		n := p.runCommand(x[1], x[2], x[3], x[4], x[5])
		if remoteShell.Failed {
			t.second(1)
		} else {
			t.second(0)
		}
		return n
	case controlState:
		return p.describe(x[1], x[2], x[3])
	case controlRead, controlWrite:
		if x[1] < 1 || x[1] > maxProcesses {
			return ^uint64(2) // ESRCH
		}
		q := processes[x[1]-1]
		// A short-lived container can exit between two reads. When the
		// client follows a run, match the name as well as the slot, then
		// drain the same ring from the log saved by bury.
		if x[5] != 0 {
			name := p.user(x[5], 48, vm.Read)
			if name == nil {
				return badAddress
			}
			if q == nil || !q.temporary || string(q.name[:]) != string(name) {
				if x[0] == controlRead {
					for i := range remote.ended {
						e := &remote.ended[i]
						if e.slot == x[1] && string(e.name[:]) == string(name) {
							n := p.readOutput(t, &e.log, e.logged)
							t.second(^uint64(e.status)) // final bytes and exit code
							return n
						}
					}
				}
				return ^uint64(2)
			}
		}
		if q == nil {
			return ^uint64(2)
		}
		if x[0] == controlRead {
			return p.readOutput(t, &q.log, q.logged)
		}
		q = q.terminal()
		n := min(x[3], q.input.Space())
		if n == 0 && x[3] != 0 {
			return again
		}
		src := p.user(x[2], n, vm.Read)
		if src == nil && n != 0 {
			return badAddress
		}
		for _, ch := range src {
			q.consoleByte(ch)
		}
		q.kick()
		return n
	case controlUpdate:
		return p.receive(x[1], x[2], x[3], x[4], x[5])
	case controlUpdateRecord:
		return p.describeUpdate(x[1], x[2])
	}
	return invalid
}

func (p *process) readOutput(t *thread, log *[consoleOutput]byte, logged uint64) uint64 {
	x := &t.x
	from := max(x[2], logged-min(logged, consoleOutput))
	n := min(logged-min(logged, from), x[4])
	dst := p.user(x[3], n, vm.Write)
	if dst == nil && n != 0 {
		return badAddress
	}
	for i := range dst {
		dst[i] = log[(from+uint64(i))%consoleOutput]
	}
	t.second(from)
	return n
}

func (p *process) listGuests(addr, size uint64) uint64 {
	const record = uint64(unsafe.Sizeof(guestRecord{}))
	n := uint64(0)
	for i, q := range processes {
		if q == nil {
			continue
		}
		if n+record > size {
			break
		}
		words := p.words(addr+n, record/8, vm.Write)
		if words == nil {
			return badAddress
		}
		r := (*guestRecord)(unsafe.Pointer(&words[0]))
		*r = guestRecord{uint64(i + 1), q.ran / (q.hz / 1000), q.used, q.logged, 0, q.name}
		if q.network != &network {
			r.address = uint64(q.network.Address)
		}
		n += record
	}
	return n
}

func (p *process) runCommand(line, length, output, size, cwd uint64) uint64 {
	if length > shell.MaxLine {
		return invalid
	}
	src := p.user(line, length, vm.Read)
	if src == nil {
		return badAddress
	}
	text := remoteLine[:]
	n := copy(text, src)
	for _, ch := range text[:n] {
		if ch < 32 || ch >= 127 {
			return invalid
		}
	}
	// The service holds no global working directory. Each remote session
	// supplies its own. Internal management commands always use the main disk.
	remoteShell.SetDirectory(nil)
	if cwd != 0 {
		var dir [fs.HostPath]byte
		if p.user(cwd, fs.HostPath, vm.Write) == nil {
			return badAddress
		}
		n, err := p.userString(cwd, dir[:])
		if err != 0 || !remoteShell.SetDirectory(dir[:n]) {
			return invalid
		}
	}
	capture.active, capture.size, caller = true, 0, p
	remoteShell.Internal = cwd == 0
	action := remoteShell.Run(text[:n])
	remoteShell.Internal = false
	if action == shell.PowerOff || action == shell.Reboot {
		powerWanted, powerAt = action, counter()+frequency()/2
	}
	capture.active, caller = false, nil
	if cwd != 0 {
		p.activate()
		dest := p.user(cwd, fs.HostPath, vm.Write)
		if dest == nil {
			return badAddress
		}
		n := copy(dest, remoteShell.Directory())
		dest[n] = 0
	}
	return p.answer(output, size)
}

// answer copies what was captured. Other processes may have started or ended
// meanwhile.
func (p *process) answer(output, size uint64) uint64 {
	p.activate()
	count := min(uint64(capture.size), size)
	dst := p.user(output, count, vm.Write)
	if dst == nil && count != 0 {
		return badAddress
	}
	copy(dst, remote.output[:count])
	return count
}

// bury keeps the last output of a process that ends.
func (p *process) bury() {
	slot := remote.next
	for i := range remote.ended {
		if remote.ended[i].name == p.name {
			slot = i // one log for each name
		}
	}
	if slot == remote.next {
		remote.next = (remote.next + 1) % len(remote.ended)
	}
	e := &remote.ended[slot]
	e.name, e.logged, e.slot, e.status = p.name, p.logged, 0, byte(p.exitCode)
	if p.temporary {
		e.slot = uint64(p.slot + 1)
	}
	copy(e.log[:], p.log[:])
}

func printLog(name []byte) { printSelectedLog(name, nil) }

// Timmy prefixes each complete line with the service name and " | ".
// The ring can wrap anywhere, including in the middle of a prefix.
func logLineMatches(log *[consoleOutput]byte, at, end uint64, project *guest.Project) bool {
	if project == nil || project.Count == 0 {
		return true
	}
	var name [fs.MaxName]byte
	for n := 0; n <= len(name) && at+2 < end; n++ {
		b := log[at%consoleOutput]
		if b == ' ' && log[(at+1)%consoleOutput] == '|' && log[(at+2)%consoleOutput] == ' ' {
			return project.Selects(name[:n])
		}
		if b == '\n' || n == len(name) {
			break
		}
		name[n] = b
		at++
	}
	return false
}

func printSelectedLog(name []byte, project *guest.Project) {
	var key [48]byte
	copy(key[:], name)
	show := func(log *[consoleOutput]byte, logged uint64) {
		start, selected := true, false
		for at := logged - min(logged, consoleOutput); at < logged; at++ {
			if start {
				selected = logLineMatches(log, at, logged, project)
			}
			b := log[at%consoleOutput]
			if selected {
				put(b)
			}
			start = b == '\n'
		}
		put('\n')
	}
	for _, p := range processes {
		if p != nil && p.name == key {
			show(&p.log, p.logged)
			return
		}
	}
	for i := range remote.ended {
		if e := &remote.ended[i]; e.name == key && len(name) != 0 {
			show(&e.log, e.logged)
			return
		}
	}
	printText("no output of ")
	printBytes(name)
	put('\n')
}

func hasFile(name string) bool {
	_, err := volume.Read([]byte(name))
	return err == fs.OK
}

func apiProcess() *process {
	for _, p := range processes {
		if p != nil && p.admin && !p.asks {
			return p
		}
	}
	return nil
}

// superviseAPI starts the service, again if it ended, and carries out a
// delayed reboot.
func superviseAPI() {
	now := counter()
	if powerAt != 0 && now >= powerAt {
		powerAction(powerWanted)
	}
	if capture.active || foreground != nil || now < apiCheck {
		return
	}
	apiCheck = now + 2*frequency()
	if volume.Mounted() && network.Up() && load32(bootToolSize) != 0 && apiProcess() == nil && hasFile(apiOn) && hasFile(passwordFile) {
		capture.active, capture.size = true, 0 // no messages on the console
		launch([]byte("api"), nil, []byte("serve"), []byte("8443"))
		capture.active = false
	}
}

func apiCommand(args []byte) {
	op, extra := shell.Word(args)
	if len(extra) != 0 {
		op = []byte("?")
	}
	err := fs.OK
	switch string(op) {
	case "":
	case "on":
		if !hasFile(passwordFile) {
			commandError("The machine has no password yet. Choose one with the command password.\n")
			return
		}
		err = volume.Touch([]byte(apiOn))
		apiCheck = 0
	case "off":
		if err = volume.Remove([]byte(apiOn)); err == fs.NotFound {
			err = fs.OK
		}
		if p := apiProcess(); p != nil && err == fs.OK {
			if p == caller {
				p.exited = true
			} else {
				p.end()
			}
		}
	default:
		commandError("usage: api [on|off]\n")
		return
	}
	if err != fs.OK {
		printError(err)
		return
	}
	if !hasFile(apiOn) {
		printText("The management service is off. Start it with api on.\n")
		return
	}
	if !hasFile(apiPrint) || !network.Up() {
		printText("The management service starts. Type api for its address.\n")
		return
	}
	printText("Management API:  https://")
	printIP(network.Address)
	printText(":8443\nOn a computer:   capy login ")
	printIP(network.Address)
	printText("\nBefore you type the password, compare the\nSHA-256 fingerprint of the certificate:\n")
	hash, _ := volume.Read([]byte(apiPrint))
	for i, ch := range hash {
		if i == len(hash)/2+1 {
			put('\n')
		}
		put(ch)
	}
	put('\n')
}

func sshCommand(args []byte) {
	op, extra := shell.Word(args)
	if len(extra) != 0 {
		op = []byte("?")
	}
	err := fs.OK
	switch string(op) {
	case "":
	case "on":
		if !hasFile(passwordFile) || !hasFile(apiOn) {
			commandError("Set a password and start management with api on first.\n")
			return
		}
		err = volume.Touch([]byte(sshOn))
	case "off":
		if err = volume.Remove([]byte(sshOn)); err == fs.NotFound {
			err = fs.OK
		}
		if p := apiProcess(); p != nil && err == fs.OK {
			p.sshReady = false
		}
	default:
		commandError("usage: ssh [on|off]\n")
		return
	}
	if err != fs.OK {
		printError(err)
		return
	}
	if !hasFile(sshOn) {
		printText("SSH and SFTP are off. Start them with ssh on.\n")
		return
	}
	if !hasFile(apiOn) {
		printText("SSH and SFTP are enabled. Start management with api on.\n")
		return
	}
	if p := apiProcess(); p == nil || !p.sshReady || !network.Up() {
		printText("SSH and SFTP are starting. Type ssh for the address or log api for errors.\n")
		return
	}
	printText("SSH and SFTP:  ssh capy@")
	printIP(network.Address)
	printText("\nCompare the Ed25519 host key fingerprint before logging in:\n")
	hash, _ := volume.Read([]byte("ssh.print"))
	printBytes(hash)
	put('\n')
}
