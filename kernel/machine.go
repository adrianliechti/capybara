//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/recovery"
	"github.com/adrianliechti/capybara/internal/shell"
)

// guestNames are the guests that the launcher from the boot loader can have, in
// the order of the bits in bootGuests. bootMode is the number of the one that
// starts in place of the shell, from one on.
var guestNames = [...]string{"mola", "timmy"}

// bundledGuest tells whether the machine came with a guest of this name.
func bundledGuest(name []byte) bool {
	for i, known := range guestNames {
		if known == string(name) {
			return load32(bootGuestSize) != 0 && load32(bootGuests)>>i&1 != 0
		}
	}
	return false
}

// loadGuest starts the guest that NAME.vm describes. Without such a file, a
// bundled one can run by its name. It returns nil after a message.
func loadGuest(name []byte) *process {
	if string(name) == "sshd" || string(name) == "moled" {
		commandError("The names sshd and moled are reserved for services.\n")
		return nil
	}
	var file [fs.MaxName]byte
	var config []byte
	n := copy(file[:], name)
	n += copy(file[n:], guest.Suffix)
	data, err := volume.Read(file[:n])
	switch {
	case err == fs.OK && len(name)+len(guest.Suffix) <= len(file) && !isPath(name):
		config = data
	case bundledGuest(name):
		if string(name) == "timmy" {
			printText(timmyHelp)
			return nil
		}
		config = []byte("guest=mola")
	case string(name) == "mola" || string(name) == "timmy":
		printText("This image has no guest of that name. See help.\n")
		return nil
	default:
		printText("no file ")
		printBytes(name)
		printText(guest.Suffix + ", for example: write web.vm image=mola disk=web memory=256\n")
		return nil
	}
	return launch(name, config, nil, nil)
}

func startGuest(name []byte, attach bool) bool {
	p := loadGuest(name)
	if p == nil {
		return false
	}
	forget(name) // it would start twice
	if attach {
		if !p.config.Console {
			if p.native() {
				printText("Starting application. Ctrl-C to interrupt, Ctrl-T to detach, Ctrl-] to stop.\n")
			} else {
				printText("Starting Roomette at " + userMode + ". Type exit to return, Ctrl-T to detach, Ctrl-] to stop.\n")
			}
		}
		p.attachGuest(false)
	} else if !p.streamToLauncher() {
		printText("Started process ")
		printNumber(uint64(p.slot + 1))
		printText(".\n")
	}
	return true
}

// startConfigured runs the background guests before setup and the first
// console guest afterwards. Volume.Next visits names in alphabetical order.
func startConfigured(local bool) bool {
	start := counter()
	for entry, ok := volume.Next(0, nil); ok; entry, ok = volume.Next(0, entry.Name) {
		name := entry.Name
		n := len(name) - len(guest.Suffix)
		if n <= 0 || string(name[n:]) != guest.Suffix {
			continue
		}
		text, err := volume.Read(name)
		var config guest.Config
		if err != fs.OK || config.Parse(text) != "" || config.Console != local || !local && !config.Autostart {
			continue
		}
		awaitDisks(&config, start)
		if local {
			printText("\nStarting ")
			printBytes(name[:n])
			printText("...\n")
			return startGuest(name[:n], true)
		}
		printBytes(name[:n])
		printText(": ")
		startGuest(name[:n], false)
	}
	return false
}

// awaitDisks gives the USB and SATA disks that a guest needs some time to
// appear, and more to those that turn.
func awaitDisks(config *guest.Config, start uint64) {
	missing := func(name []byte) bool {
		if drive, whole := wholeUnit(name); whole {
			return drive == nil
		}
		if guest.BindSource(name) {
			key, _ := guest.SplitMount(name)
			return len(key) != 0 && mountedStore(key) == nil
		}
		disk, _ := guest.SplitVolume(name)
		return len(disk) != 0 && mountedStore(disk) == nil
	}
	wait := func() bool {
		if missing(config.Image) {
			return true
		}
		for _, name := range config.Disks[:config.DiskCount] {
			if missing(name) {
				return true
			}
		}
		return false
	}
	for len(units) != 0 && wait() {
		if passed := (counter() - start) / frequency(); passed >= 15 || passed >= 3 && !unitStarts() {
			break
		}
		step()
	}
}

// isPath tells whether a name is in a directory. Guests are not.
func isPath(name []byte) bool {
	for _, ch := range name {
		if ch == '/' {
			return true
		}
	}
	return false
}

func printBytes(b []byte) {
	for _, ch := range b {
		put(ch)
	}
}

func words3(args []byte) (a, b, c []byte, ok bool) {
	a, args = shell.Word(args)
	b, args = shell.Word(args)
	c, args = shell.Word(args)
	a2, _ := shell.Word(args)
	return a, b, c, len(a2) == 0
}

func findProcess(arg []byte) *process {
	p := lookupProcess(arg)
	if p == nil || p.hostShell() {
		commandError("no such process, try ps\n")
		return nil
	}
	return p
}

func lookupProcess(arg []byte) *process {
	n := 0
	for _, ch := range arg {
		if ch < '0' || ch > '9' || n > maxProcesses {
			n = 0
			break
		}
		n = n*10 + int(ch-'0')
	}
	if n >= 1 && n <= len(processes) && processes[n-1] != nil {
		return processes[n-1]
	}
	for _, p := range processes {
		if n == 0 && p != nil && string(nameOf(&p.name)) == string(arg) {
			return p
		}
	}
	return nil
}

// machineCommand runs the shell's commands for guests. It hands the console
// over by returning Attached.
func machineCommand(cmd, args []byte) shell.Action {
	arg, more := shell.Word(args)
	if hasHostShell() && (string(cmd) == "timmy" || string(cmd) == "mola" ||
		string(cmd) == "start" && (string(arg) == "mola" || string(arg) == "timmy")) &&
		(caller == nil || !caller.hostLauncher() && !caller.web) {
		commandError("Run that command in Zsh.\n")
		return shell.Continue
	}
	if !capture.active && len(more) == 0 && shell.Report(cmd, arg) {
		var line [32]byte
		n := copy(line[:], cmd)
		if len(arg) > 0 {
			n += copy(line[n:], " --json")
		}
		runTool([]byte("inspect"), line[:n], nil)
		return shell.Continue
	}
	if capture.active && (string(cmd) == "mola" || string(cmd) == "attach" || string(cmd) == "password") {
		commandError("unavailable on this console\n")
		return shell.Continue
	}
	switch string(cmd) {
	case "zsh":
		if capture.active || len(arg) != 0 || !hasHostShell() {
			commandError("zsh needs a local console and an image with host tools\n")
		} else if startLocalShell() {
			return shell.Attached
		}
	case "machine", "guests":
		commandError("usage: machine [--json] or guests [--json]\n")
	case "ssh":
		sshCommand(args)
	case "web":
		webCommand(args)
	case "mole":
		moleCommand(args)
	case "password":
		if len(arg) != 0 {
			printText("usage: password, which asks for it\n")
		} else if !volume.Mounted() {
			printError(fs.NoVolume)
		} else if askPassword(false) {
			return shell.Attached
		}
	case "keyboard":
		keyboardCommand(args)
	case "wifi":
		return wifiCommand(args)
	case "crash":
		crashCommand(args)
	case "date":
		dateCommand(args)
	case "update":
		updateCommand(args)
	case "log":
		printLog(arg)
	case "logs":
		printEvents()
	case "timmy":
		return timmyCommand(args)
	case "mola":
		if startGuest(cmd, true) {
			return shell.Attached
		}
	case "start":
		if !startGuest(arg, false) {
			commandShell().Failed = true
		}
	case "volume":
		volumeCommand(args)
	case "disk":
		driveCommand(args)
	case "ps":
		listProcesses()
	case "mem":
		printText("total ")
		printNumber(frames.Total() >> 10)
		printText(" KiB, free ")
		printNumber(frames.Free() >> 10)
		printText(" KiB\n")
	case "temp":
		temperatureCommand()
	case "attach":
		if p := findProcess(arg); p != nil {
			p.attachGuest(true)
			return shell.Attached
		}
	case "kill":
		if parseNumber(arg, 1<<32) == 0 && forget(arg) {
			break // it was to start again
		}
		if p := findProcess(arg); p != nil {
			if p == caller {
				p.exited, p.exitCode = true, 137 // it still runs this command
			} else if p == attached {
				p.leaveScreen()
				p.end()
				guestStopped()
			} else {
				p.end()
			}
		}
	}
	return shell.Continue
}

func listProcesses() {
	printText("ID  NAME      CPU ms  MEMORY KiB  CPU  ADDRESS\n")
	for i, p := range processes {
		if p == nil {
			continue
		}
		printNumber(uint64(i + 1))
		if i < 9 {
			put(' ')
		}
		printText("  ")
		n := 0
		for ; n < len(p.name) && p.name[n] != 0; n++ {
			put(p.name[n])
		}
		for put(' '); n < 9; n++ {
			put(' ')
		}
		printNumber(p.ran / (p.hz / 1000))
		printText("  ")
		printNumber(p.used >> 10)
		printText("  ")
		first := true
		for i := range uint32(maxCPUs) {
			if p.uses(i) {
				if !first {
					put(',')
				}
				first = false
				printNumber(uint64(i))
			}
		}
		if p.network != &network {
			printText("  ")
			if p.network.Up() {
				printIP(p.network.Address)
			} else {
				printText("none yet, see net")
			}
		}
		if p.times != 0 {
			printText("  restarts ")
			printNumber(p.times)
			printText(", the last after ")
			printEnd(p.last)
		}
		put('\n')
	}
	for i := range revivals {
		if w := &revivals[i]; w.name[0] != 0 {
			printText("-   ")
			printBytes(nameOf(&w.name))
			put(' ')
			w.printPlan()
			printText(" (kill ")
			printBytes(nameOf(&w.name))
			printText(" keeps it off)\n")
		}
	}
	if crashRow >= recovery.MaxRow {
		printText("Guests did not start by themselves after crash ")
		printNumber(uint64(crashRow))
		printText(" in a row, see " + crashLog + ". They will after a reboot.\n")
	}
}
