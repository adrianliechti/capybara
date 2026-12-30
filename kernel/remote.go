//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/recovery"
	"github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/vm"
)

// The management service is a user process with a private system call. It
// gives commands to a shell of its own, and reads and writes consoles. The
// boot-supplied system executable has a smaller, separately checked subset.
const (
	sysControl = 0x4350
	sshPort    = 22

	controlShare    = 14 // handle-relative file service for nfsd only
	controlEvents   = 13 // last n system events, output, size -> bytes
	controlShell    = 12 // SSH channel to a native shell family
	controlExec     = 11 // attach to a running container through its launcher
	controlRegistry = 9  // Timmy registry credentials for this boot
	controlProject  = 8  // launcher registers resources, then reports service state
	controlFiles    = 7  // operation, name, offset, data, length
	controlResolve  = 0  // console name or number, length -> slot, process ID
	controlRun      = 1  // line, length, output, size, optional cwd (in/out) -> bytes
	controlRead     = 2  // process, position, data, size, optional name -> bytes, position
	controlWrite    = 3  // process, data, size -> bytes
	controlCopy     = 5  // private volume transfer, see fs.CopyDisk
	controlState    = 4  // what, output, size -> bytes of JSON, see state.go

	sshMode = "ssh.mode" // on or off, persists across restarts
)

// endedLog keeps what a guest wrote last.
type endedLog struct {
	status      byte
	pid         uint64 // exact process followed by a host launcher
	slot        uint64 // process number of a temporary container, or 0
	name        [48]byte
	logged      uint64
	log         [consoleOutput]byte
	diagnostics consoleErrors
}

var remote *serviceMemory

type serviceMemory struct {
	events recovery.Events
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
	sshCheck    uint64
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
	remoteShell = shell.Shell{FS: volume, Remote: true, Busy: activeSettings, Find: volumeOf, Media: externalPath, Now: fileTime, Mounts: listMounts, Put: put, Network: remoteNetwork, Machine: machineCommand}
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
	if p == export.worker {
		if uint32(x[0]) == controlShare {
			return export.files(t)
		}
		return unsupported
	}
	if p.inspect {
		switch x[0] {
		case controlState:
			return p.describe(x[1], x[2], x[3])
		case controlUpdateRecord:
			return p.describeUpdate(x[1], x[2])
		case controlFiles:
			if x[1] == fs.HostRead {
				return p.hostFiles(t)
			}
		}
		return unsupported
	}
	if p.hostSystem() {
		// Never give the shell or an ordinary guest the general SSH
		// service interface. Only the staged reporting tool gets this set.
		switch x[0] {
		case controlEvents:
			first, rest := remote.events.Last(x[1])
			n := uint64(len(first) + len(rest))
			if n > x[3] {
				return invalid
			}
			dst := p.user(x[2], n, vm.Write)
			if dst == nil && n != 0 {
				return badAddress
			}
			copy(dst, first)
			copy(dst[len(first):], rest)
			return n
		case controlState, controlUpdateRecord, controlUpdateStep:
		case controlRun:
			if x[5] == 0 {
				return accessDenied
			}
		case controlFiles:
			if x[1] != fs.HostRead {
				return accessDenied
			}
		default:
			return unsupported
		}
	} else if p.hostLauncher() {
		// Boot-supplied launchers get one command and its console only.
		// runCommand checks the verb against the executable, not argv[0].
		switch x[0] {
		case controlRun:
			if x[5] != 0 || p.guestPID != 0 {
				return accessDenied
			}
		case controlRead, controlWrite:
			if x[5] != 0 || p.guestPID == 0 || x[1] != p.guestPID {
				return accessDenied
			}
		default:
			return unsupported
		}
	} else if !p.admin {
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
	case controlShell:
		if p.asks || !p.admin {
			return accessDenied
		}
		return p.shellControl(t)
	case controlFiles:
		return p.hostFiles(t)
	case controlCopy:
		if p.asks {
			return unsupported
		}
		return p.copyVolume(x[1], x[2], x[3])
	case controlResolve:
		if x[2] == 0 || x[2] > uint64(len(p.name)) {
			return 0
		}
		name := p.user(x[1], x[2], vm.Read)
		if name == nil {
			return badAddress
		}
		q := lookupProcess(name)
		if q == nil || q.tool || q.hostShell() || q.admin {
			return 0
		}
		t.second(q.pid)
		return uint64(q.slot + 1)
	case controlRun:
		active := updates.job.Op != 0
		n := p.runCommand(x[1], x[2], x[3], x[4], x[5])
		if p.guestPID != 0 {
			t.second(p.guestPID + 2) // status 0, 1 and 2 are reserved
		} else {
			t.commandStatus(!active && updates.owner == p.pid)
		}
		return n
	case controlUpdateStep:
		if p.asks || updates.owner != p.pid || updates.job.Op == 0 {
			return invalid
		}
		capture.active, capture.size, remoteShell.Failed = true, 0, false
		more := advanceUpdate()
		capture.active = false
		thisCPU().yield = true
		n := p.answer(x[1], x[2]) // the second return register overlaps an argument
		t.commandStatus(more)
		return n
	case controlState:
		return p.describe(x[1], x[2], x[3])
	case controlRead, controlWrite:
		var q *process
		if x[5] == 0 {
			// A slot can be reused while the client is still attached.
			// Never deliver its keystrokes to the next occupant.
			for _, other := range processes {
				if other != nil && !other.admin && !other.tool && other.host == nil && other.pid == x[1] {
					q = other
					break
				}
			}
		} else {
			// A short-lived container can exit between two reads. When the
			// client follows a run, match the name as well as the slot, then
			// drain the same ring from the log saved by bury.
			if x[1] < 1 || x[1] > maxProcesses {
				return ^uint64(2) // ESRCH
			}
			q = processSlots[x[1]-1]
			name := p.user(x[5], 48, vm.Read)
			if name == nil {
				return badAddress
			}
			if q == nil || !q.temporary || string(q.name[:]) != string(name) {
				if x[0] == controlRead {
					for i := range remote.ended {
						e := &remote.ended[i]
						if e.slot == x[1] && string(e.name[:]) == string(name) {
							n := p.readOutput(t, &e.log, e.logged, nil)
							t.second(^uint64(e.status)) // final bytes and exit code
							return n
						}
					}
				}
				return ^uint64(2)
			}
		}
		if q == nil && x[0] == controlRead && p.guestPID != 0 {
			for i := range remote.ended {
				e := &remote.ended[i]
				if e.pid == p.guestPID {
					n := p.readOutput(t, &e.log, e.logged, &e.diagnostics)
					if n == 0 { // drain both streams before reporting exit
						t.second(^uint64(e.status))
					}
					return n
				}
			}
		}
		if q == nil {
			return ^uint64(2)
		}
		if x[0] == controlRead {
			from := x[2]
			n := p.readOutput(t, &q.log, q.logged, &q.diagnostics)
			if p.guestPID == q.pid && n <= consoleOutput {
				q.delivered = min(q.logged, max(q.delivered, from+n))
			}
			return n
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
	case controlUpdateRecord:
		return p.describeUpdate(x[1], x[2])
	}
	return invalid
}

func (p *process) readOutput(t *thread, log *[consoleOutput]byte, logged uint64, diagnostics *consoleErrors) uint64 {
	x := &t.x
	from := max(x[2], logged-min(logged, consoleOutput))
	n := min(logged-min(logged, from), x[4])
	var stream uint64
	if p.guestPID != 0 && n != 0 {
		stream = diagnostics.at(from)
		for i := uint64(1); i < n; i++ {
			if diagnostics.at(from+i) != stream {
				n = i
				break
			}
		}
	}
	dst := p.user(x[3], n, vm.Write)
	if dst == nil && n != 0 {
		return badAddress
	}
	for i := range dst {
		dst[i] = log[(from+uint64(i))%consoleOutput]
	}
	t.second(from | stream<<63)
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
	if p.hostSystem() && !shell.SystemCommand(text[:n]) {
		return accessDenied
	}
	if p.hostLauncher() {
		cmd, _ := shell.Word(text[:n])
		if string(p.programPath[:p.programLen]) == "/bin/mola" {
			if string(text[:n]) != "start mola" {
				return accessDenied
			}
		} else if string(cmd) != "timmy" {
			return accessDenied
		}
	}
	for _, ch := range text[:n] {
		if ch < 32 || ch >= 127 {
			return invalid
		}
	}
	// The service holds no global working directory. Each remote session
	// supplies its own. Internal management commands always use the main disk.
	remoteShell.SetDirectory(nil)
	if p.hostLauncher() {
		if !remoteShell.SetDirectory(p.hostCwd.get()) {
			return invalid
		}
	} else if cwd != 0 {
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
	remoteShell.Internal = cwd == 0 && !p.hostLauncher()
	action := remoteShell.Run(text[:n])
	remoteShell.Internal = false
	if (action == shell.PowerOff || action == shell.Reboot) && preparePower(action) {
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

func (t *thread) commandStatus(more bool) {
	switch {
	case more:
		t.second(2)
	case remoteShell.Failed:
		t.second(1)
	default:
		t.second(0)
	}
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
	e.pid = p.pid
	if p.streaming {
		e.diagnostics = p.diagnostics
	}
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
		if p != nil && !p.hostShell() && p.name == key {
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
	commandError("no output of ")
	printBytes(name)
	put('\n')
}

func hasFile(name string) bool {
	_, err := volume.Read([]byte(name))
	return err == fs.OK
}

func sshProcess() *process {
	for _, p := range processes {
		if p != nil && p.admin && !p.asks && !p.web && !p.cloud {
			return p
		}
	}
	return nil
}

// superviseServices starts SSH and the web console, again if they ended, and
// carries out a delayed reboot.
func superviseServices() {
	now := counter()
	if powerAt != 0 && now >= powerAt {
		powerAction(powerWanted)
	}
	if capture.active || foreground != nil || now < sshCheck {
		return
	}
	sshCheck = now + 2*frequency()
	if superviseCloud() {
		return // it may replace the host key
	}
	if volume.Mounted() && network.Up() && load32(bootToolSize) != 0 && sshProcess() == nil && sshEnabled() {
		capture.active, capture.size = true, 0 // no messages on the console
		// Keep the inbox on the main filesystem, even if the boot device
		// is a separate card. An existing folder or file is never replaced.
		if _, err := volume.Stat([]byte("update")); err == fs.NotFound {
			volume.MakeDirectory([]byte("update"))
		}
		launch([]byte("sshd"), nil, []byte("serve"), []byte("22"))
		capture.active = false
	}
	superviseWeb()
}

// On older disks these paths were ordinary files. Keep password access
// during the upgrade, but never promote an existing key or boot package
// to a management request without an administrator reviewing it first.
func legacyAccess() bool {
	_, err := volume.Stat([]byte(sshMode))
	return err == fs.NotFound && hasFile("api.on")
}

func migrateAccess() {
	if !legacyAccess() {
		return
	}
	if _, err := volume.Stat([]byte(".ssh/authorized_keys")); err == fs.NotFound && !staged() {
		volume.Write([]byte(sshMode), []byte("on"), false)
	}
}

// An upgraded disk with no explicit SSH setting inherits its old remote
// management switch. Leave the old settings intact for the fallback slot.
func sshEnabled() bool {
	if !hasFile(passwordFile) && !hasKeys() {
		return false
	}
	mode, err := volume.Read([]byte(sshMode))
	if err == fs.NotFound {
		return hasFile("api.on")
	}
	return err == fs.OK && string(mode) == "on"
}

func sshReady() bool {
	return sshProcess() != nil && network.Listens(sshPort)
}

func sshCommand(args []byte) {
	op, extra := shell.Word(args)
	if caller != nil && (caller.asks || caller.web) && string(op) == "reload" && len(extra) == 0 {
		if p := sshProcess(); p != nil {
			p.end()
		}
		if p := webProcess(); p != nil && p != caller { // which ends the sessions itself
			p.end() // with every session of the old password
		}
		sshCheck = 0
		return
	}
	if len(extra) != 0 || len(op) != 0 && string(op) != "on" && string(op) != "off" {
		commandError("usage: ssh [on|off]\n")
		return
	}
	if len(op) != 0 {
		if string(op) == "on" && !hasFile(passwordFile) && !hasKeys() {
			commandError("The machine has no password yet. Choose one with the command password.\n")
			return
		}
		if err := volume.Write([]byte(sshMode), op, false); err != fs.OK {
			printError(err)
			return
		}
		sshCheck = 0
		if p := sshProcess(); p != nil && string(op) == "off" {
			if p == caller || caller != nil && caller.hostShell() && caller.host.owner == p.pid {
				p.exited = true
			} else {
				p.end()
			}
		}
	}
	if !sshEnabled() {
		printText("SSH and SFTP are off. Start them with ssh on.\n")
		return
	}
	if !sshReady() || !network.Up() {
		printText("SSH and SFTP are starting. Type ssh for the address or log sshd for errors.\n")
		return
	}
	printText("SSH and SFTP:  " + shell.SSHCommandPrefix)
	printIP(network.Address)
	printText("\nCompare the Ed25519 host key fingerprint before logging in:\n")
	hash, _ := volume.Read([]byte("ssh.print"))
	printBytes(hash)
	put('\n')
	if legacyAccess() {
		printText("Password access only. Review /.ssh/authorized_keys and /update/capybara.update,\nthen run ssh on to enable them.\n")
	}
}
