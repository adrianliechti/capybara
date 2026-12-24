// Package shell implements Capybara's command line. The kernel
// handles machine-level actions after the shell has consumed a line.
package shell

import "github.com/adrianliechti/capybara/internal/fs"

type Action uint8

const (
	Continue Action = iota
	PowerOff
	Reboot
	Attached // a guest has the console
	Disconnect
)

const MaxLine = 1024

type Shell struct {
	FS           *fs.Volume
	Put          func(byte)
	Network      func(cmd, arg, file []byte)
	Machine      func(cmd, args []byte) Action // guests, where the kernel has them
	Remote       func(arg []byte)              // only the local Pi console controls the listener
	USB          func()
	Standalone   bool // devices with a local filesystem and no machine actions
	LineMode     bool // the client handles line editing and echo
	line         [MaxLine]byte
	n            int
	last         [MaxLine]byte
	lastN        int
	escape       byte
	overflow, cr bool
}

func (s *Shell) text(text string) {
	for i := 0; i < len(text); i++ {
		s.Put(text[i])
	}
}

func (s *Shell) bytes(b []byte) {
	for _, c := range b {
		s.Put(c)
	}
}

func (s *Shell) number(n int) {
	var buf [20]byte
	i := len(buf)
	for {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			break
		}
	}
	s.bytes(buf[i:])
}

func (s *Shell) Prompt() { s.text("capybara> ") }

// Redraw restores a partially typed command after a console notification.
func (s *Shell) Redraw() {
	s.Prompt()
	s.bytes(s.line[:s.n])
}

func (s *Shell) erase() {
	if s.n > 0 {
		s.n--
		s.text("\b \b")
	}
}

// Feed handles a console byte, accepting CR, LF and CRLF. A line that
// overflows is discarded whole, never interpreted as a truncated command.
func (s *Shell) Feed(c byte) Action {
	prevCR := s.cr
	s.cr = c == '\r'
	if c == '\n' && prevCR {
		return Continue
	}
	if s.LineMode && c != '\r' && c != '\n' {
		// A line client handles its own editing. Reject the whole line
		// on control bytes rather than interpreting terminal sequences.
		if c < 32 || c >= 127 || s.n == len(s.line) {
			s.overflow = true
		} else {
			s.line[s.n] = c
			s.n++
		}
		return Continue
	}
	switch c {
	case '\r', '\n':
		if !s.LineMode {
			s.Put('\n')
		}
		action := Continue
		if s.overflow && s.LineMode {
			s.text("error: expected up to 1024 printable ASCII bytes\n")
		} else if s.overflow {
			s.text("error: line too long (1024 bytes max)\n")
		} else if s.n > 0 {
			if !s.LineMode {
				s.lastN = copy(s.last[:], s.line[:s.n])
			}
			action = s.execute(s.line[:s.n])
		}
		s.n, s.escape, s.overflow = 0, 0, false
		if action == Continue {
			s.Prompt()
		}
		return action
	case 3, 21: // Ctrl-C / Ctrl-U
		if c == 3 {
			s.text("^C\n")
			s.Prompt()
			s.n = 0
		} else {
			for s.n > 0 {
				s.erase()
			}
		}
		s.escape, s.overflow = 0, false
		return Continue
	}
	if s.overflow {
		return Continue
	}
	switch {
	case c == 27:
		s.escape = 1
	case s.escape == 1:
		s.escape = 0
		if c == '[' || c == 'O' {
			s.escape = 2
		}
	case s.escape == 2:
		if c >= 0x40 && c <= 0x7e {
			s.escape = 0
			if c == 'A' || c == 'B' {
				for s.n > 0 {
					s.erase()
				}
				if c == 'A' {
					s.n = copy(s.line[:], s.last[:s.lastN])
					s.bytes(s.line[:s.n])
				}
			}
		}
	case c == 8 || c == 127:
		s.erase()
	case c >= 32 && c < 127:
		if s.n == len(s.line) {
			s.overflow = true
			s.Put(7)
		} else {
			s.line[s.n] = c
			s.n++
			s.Put(c)
		}
	}
	return Continue
}

func trim(b []byte) []byte {
	for len(b) > 0 && b[0] == ' ' {
		b = b[1:]
	}
	return b
}

// Word splits off the first word of a command's arguments.
func Word(b []byte) (first, rest []byte) { return word(b) }

// Consume just one delimiter after the word. Extra spaces in file
// contents, including leading and trailing spaces, are data.
func word(b []byte) ([]byte, []byte) {
	b = trim(b)
	for i, c := range b {
		if c == ' ' {
			return b[:i], b[i+1:]
		}
	}
	return b, nil
}

const fileHelp = `  ls                  list files and sizes in bytes
  touch NAME          create an empty file if absent
  write NAME [TEXT]   create or replace, no implicit newline
  append NAME TEXT    add text to the end of a file
  cat NAME            display a file
  mv OLD NEW          rename a file
  rm NAME             remove a file
  df                  show volume usage
`

const networkHelp = `  net                 show network configuration and counters
  ping HOST           send an ICMP echo request
  nslookup HOST       look up IPv4 addresses
`

const machineHelp = `  wget URL [NAME]     download HTTP(S) to console or file
  roomette, debian    start a guest and use its console (Ctrl-T detaches)
  start NAME          start the guest that the file NAME.vm describes
  ps, mem             list processes, show memory
  attach ID, kill ID  use the console of a process, end it
  log NAME            show the last output of a guest, also after its end
  volume              list, create and remove disks of guests
  api [on|off]        show, start or stop remote management over HTTPS
  clear, help, reboot, poweroff
`

const editingHelp = `
Names use letters, digits, dot, dash and underscore (1-48 bytes).
Up recalls the last command. Ctrl-U clears the line. Ctrl-C cancels.
`

func (s *Shell) list(usage bool) fs.Result {
	if !s.FS.Mounted() {
		return fs.NoVolume
	}
	count, total := 0, 0
	for i := 0; i < fs.MaxFiles; i++ {
		name, size := s.FS.Entry(i)
		if len(name) == 0 {
			continue
		}
		count++
		total += size
		if !usage {
			s.number(size)
			s.text("  ")
			s.bytes(name)
			s.Put('\n')
		}
	}
	if usage {
		s.text("WFS1  ")
		s.number(count)
		s.Put('/')
		s.number(fs.MaxFiles)
		s.text(" files, ")
		s.number(total)
		s.text(" bytes used, ")
		s.number(fs.MaxSize)
		s.text(" bytes max per file")
		if s.FS.ReadOnly() {
			s.text(" (read-only)")
		}
		s.Put('\n')
	} else if count == 0 {
		s.text("(empty)\n")
	}
	return fs.OK
}

// Run executes one command. The caller has checked that it is a line.
func (s *Shell) Run(line []byte) Action { return s.execute(line) }

func (s *Shell) execute(line []byte) Action {
	cmd, args := word(line)
	if s.Standalone {
		switch string(cmd) {
		case "net", "ping", "nslookup":
			if s.Network != nil {
				break
			}
			fallthrough
		case "wget", "poweroff", "reboot", "roomette", "debian", "start", "ps", "mem", "attach", "kill", "volume", "log", "api":
			s.text("unavailable on this board\n")
			return Continue
		}
	}
	name, rest := word(args)
	extra := len(trim(rest)) != 0
	var result fs.Result
	switch string(cmd) {
	case "":
		return Continue
	case "usb":
		if s.USB == nil {
			s.text("unavailable on this console\n")
		} else if len(name) != 0 {
			s.text("usage: usb\n")
		} else {
			s.USB()
		}
	case "remote":
		if s.Remote == nil || s.LineMode {
			s.text("unavailable on this console\n")
		} else if extra || len(name) != 0 && string(name) != "on" && string(name) != "off" {
			s.text("usage: remote [on|off]\n")
		} else {
			s.Remote(name)
		}
	case "exit":
		if !s.LineMode {
			s.text("unknown command, try help\n")
		} else if len(name) != 0 {
			s.text("usage: exit\n")
		} else {
			return Disconnect
		}
	case "net", "ping", "nslookup", "wget":
		dst, more := word(rest)
		if string(cmd) == "net" && len(name) != 0 || string(cmd) != "net" && len(name) == 0 ||
			string(cmd) != "wget" && extra || len(trim(more)) != 0 {
			if s.Standalone {
				s.text("usage: net, ping HOST or nslookup HOST\n")
			} else {
				s.text("usage: net, ping HOST, nslookup HOST or wget URL [NAME]\n")
			}
		} else if s.Network == nil {
			s.text("network offline\n")
		} else {
			s.Network(cmd, name, dst)
		}
	case "start", "attach", "kill", "log", "roomette", "debian", "ps", "mem", "volume", "api":
		free := string(cmd) == "volume" || string(cmd) == "api" // check their own arguments
		needs := cmd[0] == 's' || cmd[0] == 'a' || cmd[0] == 'k' || cmd[0] == 'l'
		switch {
		case s.Machine == nil:
			s.text("unavailable on this console\n")
		case !free && (extra || needs != (len(name) != 0)):
			s.text("usage: roomette, debian, start GUEST, ps, mem, log NAME, attach ID or kill ID\n")
		default:
			return s.Machine(cmd, args)
		}
	case "help", "ls", "df", "clear", "poweroff", "reboot":
		if len(name) != 0 {
			s.text("error: unexpected argument\n")
			return Continue
		}
		switch string(cmd) {
		case "help":
			s.text(fileHelp)
			if !s.Standalone || s.Network != nil {
				s.text(networkHelp)
			}
			if s.Remote != nil && !s.LineMode {
				s.text("  remote [on|off]     show, start or stop the LAN console\n")
			}
			if s.USB != nil {
				s.text("  usb                 show USB and keyboard input status\n")
			}
			if s.Standalone {
				s.text("  clear, help\n")
			} else {
				s.text(machineHelp)
			}
			if s.LineMode {
				s.text("  exit                disconnect\n")
			} else {
				s.text(editingHelp)
			}
		case "ls":
			result = s.list(false)
		case "df":
			result = s.list(true)
		case "clear":
			s.text("\x1b[2J\x1b[H")
		case "poweroff":
			return PowerOff
		case "reboot":
			return Reboot
		}
	case "write", "append":
		if len(name) == 0 {
			s.text("usage: write NAME [TEXT] or append NAME TEXT\n")
			return Continue
		}
		result = s.FS.Write(name, rest, cmd[0] == 'a')
	case "mv":
		dst, more := word(rest)
		if len(dst) == 0 || len(trim(more)) != 0 {
			s.text("usage: mv OLD NEW\n")
			return Continue
		}
		result = s.FS.Rename(name, dst)
	case "cat", "rm", "touch":
		if len(name) == 0 || extra {
			s.text("usage: ")
			s.bytes(cmd)
			s.text(" NAME\n")
			return Continue
		}
		switch cmd[0] {
		case 'c':
			var buf []byte
			buf, result = s.FS.Read(name)
			if result == fs.OK {
				s.bytes(buf)
				if len(buf) == 0 || buf[len(buf)-1] != '\n' {
					s.Put('\n')
				}
			}
		case 'r':
			result = s.FS.Remove(name)
		case 't':
			result = s.FS.Touch(name)
		}
	default:
		s.text("unknown command, try help\n")
	}
	if result != fs.OK {
		s.text("error: ")
		s.text(result.String())
		s.Put('\n')
	}
	return Continue
}
