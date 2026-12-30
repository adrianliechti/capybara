//go:build baremetal

package main

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
)

// Mole gives people temporary access through a controller, see internal/mole.
// Its program runs whenever the machine is enrolled, with or without SSH. It
// listens nowhere.
const moleGone = 2 // status of the program if trying again is of no use

var moleFiles = [...]string{fs.MoleConf, fs.MoleCA, fs.MoleKey, fs.MoleCert, fs.MoleJoin, fs.MolePorts}

var mole struct {
	stopped bool // the enrollment is not usable
	line    [240]byte
	size    int // of what the last program said about its end
}

func moleProcess() *process {
	for _, p := range processes {
		if p != nil && p.mole {
			return p
		}
	}
	return nil
}

func moleEnabled() bool { return hasFile(fs.MoleConf) || hasFile(fs.MoleJoin) }

func superviseMole() {
	if volume.Mounted() && network.Up() && load32(bootToolSize) != 0 && !mole.stopped && moleProcess() == nil && moleEnabled() {
		capture.active, capture.size = true, 0 // no messages on the console
		launch([]byte("moled"), nil, []byte("mole"), []byte("agent"))
		capture.active = false
	}
}

// readMole keeps the last line about the state. Those about who has access
// start with a space.
func (p *process) readMole() {
	start := p.logged - min(p.logged, consoleOutput)
	end := p.logged
	for end > start {
		if p.log[(end-1)%consoleOutput] == '\n' {
			end--
			continue
		}
		at := end
		for at > start && p.log[(at-1)%consoleOutput] != '\n' {
			at--
		}
		if p.log[at%consoleOutput] != ' ' && (at > start || start == 0) {
			mole.size = 0
			for ; at < end && mole.size < len(mole.line); at++ {
				if b := p.log[at%consoleOutput]; b >= ' ' && b <= '~' {
					mole.line[mole.size] = b
					mole.size++
				}
			}
			return
		}
		end = at
	}
}

// moleEnded goes on after the program has ended, without a word on the console.
func (p *process) moleEnded() {
	if !p.userStop && p.exitCode != endedKilled {
		p.readMole()
		var line eventLine
		line.warning = true
		line.text("Mole: ")
		for _, b := range mole.line[:mole.size] {
			if line.n < len(line.data) {
				line.data[line.n] = b
				line.n++
			}
		}
		line.record()
	}
	mole.stopped = p.exitCode == moleGone
	p.remove()
}

func moleCommand(args []byte) {
	c, ok := shell.ParseMole(args)
	if !ok {
		commandError("usage: mole, mole join https://SERVER TOKEN [/CA-FILE], mole ports [PORT[=NAME],...|off] or mole leave\n")
		return
	}
	switch string(c.Action) {
	case "join":
		if hasFile(fs.MoleConf) {
			commandError("This machine is in Mole already. To move it, use mole leave first.\n")
			return
		}
		if err := volume.SaveSetting(hostBytes(fs.MoleJoin), c.Rest); err != fs.OK {
			printError(err)
			return
		}
		stopMole()
		mole.stopped, mole.size, sshCheck = false, 0, 0
	case "ports":
		portsOfMole(c.Rest)
		return
	case "leave":
		if !moleEnabled() {
			commandError("This machine is not in Mole.\n")
			return
		}
		for _, name := range moleFiles {
			if err := volume.Remove(hostBytes(name)); err != fs.OK && err != fs.NotFound {
				printError(err)
				return
			}
		}
		mole.stopped, mole.size = false, 0
		stopMole()
		printText("This machine left Mole. Unenroll it in the console of Mole too.\n")
		return
	}
	p := moleProcess()
	switch {
	case !moleEnabled():
		if mole.size != 0 {
			printMole()
		}
		printText("This machine is not in Mole. Create an enrollment for Linux there, then use mole join.\n")
		return
	case mole.stopped:
		printMole()
		printText("Use mole leave, and then mole join with a new token.\n")
		return
	case !network.Up():
		printText("Mole waits for the network.\n")
		return
	case p != nil && !p.exited:
		p.readMole()
	}
	if mole.size == 0 {
		printText("Mole is starting.\n")
		return
	}
	printMole()
}

// portsOfMole changes or shows the ports. Which of them lead somewhere depends on
// the workloads, see connect in socket.go.
func portsOfMole(list []byte) {
	if !hasFile(fs.MoleConf) {
		commandError("This machine is not in Mole.\n")
		return
	}
	err := fs.OK
	if string(list) == "off" {
		if err = volume.Remove(hostBytes(fs.MolePorts)); err == fs.NotFound {
			err = fs.OK
		}
	} else if len(list) != 0 {
		// The file has a line for each port.
		var text [shell.MaxLine + 1]byte
		n := copy(text[:], list)
		for i, b := range text[:n] {
			if b == ',' {
				text[i] = '\n'
			}
		}
		text[n] = '\n'
		err = volume.SaveSetting(hostBytes(fs.MolePorts), text[:n+1])
	}
	if err != fs.OK {
		printError(err)
		return
	}
	saved, err := volume.Read(hostBytes(fs.MolePorts))
	if err != fs.OK || len(saved) == 0 {
		printText("Mole offers no ports.\n")
		return
	}
	printText("Mole offers these ports of workloads:\n")
	printBytes(saved)
}

func printMole() {
	printBytes(mole.line[:mole.size])
	put('\n')
}

// stopMole ends the program with all its sessions, also the one that asks.
func stopMole() {
	if p := moleProcess(); p != nil {
		if p == caller {
			p.exited = true // the controller wants it, which moleEnded reports
		} else if caller != nil && caller.hostShell() && caller.host.owner == p.pid {
			p.exited, p.exitCode = true, endedKilled
		} else {
			p.end()
		}
	}
}
