//go:build baremetal

package main

import "github.com/adrianliechti/capybara/internal/shell"

func startGuest(debian, attach bool) bool {
	kind := "roomette"
	if debian {
		kind = "debian"
	}
	p := launch(kind, debian, nil, nil)
	if p == nil {
		return false
	}
	if attach {
		printText("Starting Roomette at " + userMode + ". Type exit to return, Ctrl-T to detach, Ctrl-] to stop.\n")
		p.attach()
	} else {
		printText("Started process ")
		printNumber(uint64(p.slot + 1))
		printText(".\n")
	}
	return true
}

func findProcess(arg []byte) *process {
	n := 0
	for _, ch := range arg {
		if ch < '0' || ch > '9' || n > maxProcesses {
			n = 0
			break
		}
		n = n*10 + int(ch-'0')
	}
	if n >= 1 && n <= maxProcesses && processes[n-1] != nil {
		return processes[n-1]
	}
	printText("no such process, try ps\n")
	return nil
}

// machineCommand runs the shell's commands for guests. It hands the console
// over by returning Attached.
func machineCommand(cmd, arg []byte) shell.Action {
	switch string(cmd) {
	case "roomette", "debian":
		if startGuest(cmd[0] == 'd', true) {
			return shell.Attached
		}
	case "start":
		if string(arg) != "roomette" && string(arg) != "debian" {
			printText("usage: start roomette or start debian\n")
			break
		}
		startGuest(arg[0] == 'd', false)
	case "ps":
		listProcesses()
	case "mem":
		printText("total ")
		printNumber(frames.Total() >> 10)
		printText(" KiB, free ")
		printNumber(frames.Free() >> 10)
		printText(" KiB\n")
	case "attach":
		if p := findProcess(arg); p != nil {
			first := uint64(0)
			if p.logged > consoleOutput {
				first = p.logged - consoleOutput
			}
			for ; first < p.logged; first++ {
				serialPut(p.log[first%consoleOutput])
			}
			p.attach()
			return shell.Attached
		}
	case "kill":
		if p := findProcess(arg); p != nil {
			p.remove()
		}
	}
	return shell.Continue
}

func listProcesses() {
	printText("ID  NAME      CPU ms  MEMORY KiB\n")
	for i, p := range processes {
		if p == nil {
			continue
		}
		printNumber(uint64(i + 1))
		if i < 9 {
			put(' ')
		}
		printText("  ")
		printText(p.kind)
		for n := len(p.kind); n < 10; n++ {
			put(' ')
		}
		printNumber(p.ran / (p.hz / 1000))
		printText("  ")
		printNumber(p.used >> 10)
		put('\n')
	}
}
