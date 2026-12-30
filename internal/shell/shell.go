// Package shell implements Capybara's command line. The kernel
// handles machine-level actions after the shell has consumed a line.
package shell

import (
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media"
)

type Action uint8

const (
	Continue Action = iota
	PowerOff
	Reboot
	Attached // a guest has the console
)

const MaxLine = 1024

// The SSH server, the console and first-boot setup share one login.
const (
	SSHUser          = "root"
	SSHCommandPrefix = "ssh " + SSHUser + "@"
)

type Shell struct {
	Media        func(path []byte) (*media.Volume, []byte)
	Now          func() uint64
	Expanded     [MaxLine + 1]byte // working space for the command callback
	FS           *fs.Volume
	Mounts       func(uuid bool)                        // show the prepared disks under /mnt
	Busy         func(path []byte) bool                 // protects active guest files from deletion or rename
	Remote       bool                                   // remote commands cannot edit system credentials
	Find         func(path []byte) (*fs.Volume, []byte) // for several disks, instead of FS
	Put          func(byte)
	Network      func(cmd, arg, file []byte)
	Machine      func(cmd, args []byte) Action // guests, where the kernel has them
	USB          func()
	Guests       [2]string                // those that came with the kernel, or nothing
	Internal     bool                     // management tasks can access the machine keys
	Failed       bool                     // the last command printed a diagnostic
	Wifi         bool                     // built with a Wi-Fi driver
	HostShell    bool                     // local zsh is available in the boot image
	Standalone   bool                     // devices with a local filesystem and no machine actions
	Exec         func(line []byte) Action // run a line in the SSH session
	cwd          [fs.HostPath]byte
	cwdLen       int
	paths        [2][fs.HostPath]byte
	line         [MaxLine]byte
	n            int
	last         [MaxLine]byte
	lastN        int
	escape       byte
	overflow, cr bool
}

func (s *Shell) fail(text string) { s.Failed = true; s.text(text) }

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

func (s *Shell) Prompt() { s.text("capybara:"); s.bytes(s.Directory()); s.text("> ") }

// Redraw restores a partially typed command after a console notification.
func (s *Shell) Redraw() {
	s.Prompt()
	s.bytes(s.line[:s.n])
}

func (s *Shell) erase() {
	if s.n > 0 {
		s.n--
		for s.n > 0 && s.line[s.n]&0xc0 == 0x80 {
			s.n--
		}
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
	switch c {
	case '\r', '\n':
		s.Put('\n')
		action := Continue
		if s.overflow {
			s.fail("error: line too long (1024 bytes max)\n")
		} else if s.n > 0 {
			s.lastN = copy(s.last[:], s.line[:s.n])
			if s.Exec != nil {
				action = s.Exec(s.line[:s.n])
			} else {
				action = s.execute(s.line[:s.n])
			}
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
	case c >= 32 && c != 127:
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

const fileHelp = `  ls [DIR]            list files and sizes in bytes
  cd [DIR], pwd       change or print the current directory
  touch NAME          create an empty file if absent
  write NAME [TEXT]   create or replace, no implicit newline
  append NAME TEXT    add text to the end of a file
  cat NAME            display a file
  mkdir DIR           create a directory
  mv OLD NEW          rename a file, or move it to a directory
  rm NAME             remove a file or an empty directory
  df                  show how many files and bytes there are
`

const networkHelp = `  net                 show network configuration and counters
  ping HOST           send an ICMP echo request
  nslookup HOST       look up IPv4 addresses
`

const machineHelp = `  wget URL [NAME]     download HTTP(S) to console or file
  start NAME          start the guest that the file NAME.vm describes
  ps, mem             list processes, show memory
  machine, guests     show this host or its running and saved guests
  --json              add to machine, guests, disk, volume or update
  temp                show the temperature, the fan and warnings about power
  attach ID, kill ID  use the console of a process, end it
  log NAME            show the last output of a guest, also after its end
  logs                show the latest 50 system events from this boot
  volume              list, create, clone and remove disks of guests
  volume import NAME BYTES, image import NAME BYTES  read SSH stdin
  volume export NAME [--clone] [--gzip]             write SSH stdout
  disk                list the disks, test the speed, format one for Capybara
  ssh [on|off]        show, start or stop SSH and SFTP on port 22
  web [on|off]        show, start or stop the web console on port 8443
  mole                show the connection to Mole for temporary access
  mole join URL TOKEN [/CA]  enroll there, mole leave ends it
  mole ports [LIST|off]      tunnels to published ports, e.g. 8080=Shop,5432
  password            choose the management password
  keyboard [LAYOUT]   show or choose what is on the keys: us, uk, de or ch
  date [sync]         show the time (UTC) and its source, ask the server now
  update [check]      show versions or verify /update/capybara.update
  update switch       restart with the other version
  reboot              install a staged update if present, then restart
  clear, help, poweroff
`

const diskHelp = `
The main disk is mounted at /. Use ls /.volumes for its block volumes.
ls /mnt lists other disks. Use disk label DEVICE NAME for a WFS2 disk.
Enclose external paths with spaces in quotes, e.g. cat "my file.txt".
Use disk unmount DEVICE for passthrough and disk mount DEVICE [ro] to return.
disk test /mnt/NAME [MIB] checks sequential and random reads and writes.
disk test ram / [MIB] tests a fresh WFS2 filesystem in RAM (1-4 MiB).
disk test ram /mnt/NAME [MIB] runs on a private RAM copy (1-4 MiB).
cd /mnt/archive or cd /mnt/by-uuid/UUID selects the same disk.
ls /mnt/archive/.volumes lists block volumes. For a new one try
volume create /mnt/archive/.volumes/data 4096.
`

const editingHelp = `
WFS2 names use letters, digits, dot, dash and underscore (1-48 bytes).
A path is like dir/name.
Up recalls the last command. Ctrl-U clears the line. Ctrl-C cancels.
`

func (s *Shell) protected(d *fs.Volume, path []byte) bool {
	if s.Internal {
		return false
	}
	switch string(path) {
	case "api.key", "ssh.key", "web.key", "wifi.key":
		return true
	case "crash.log", "crash.stop", "keyboard":
		return false
	}
	if d == s.FS && fs.Setting(path) {
		return s.Remote || fs.Secret(path)
	}
	return s.Remote && fs.ManagementFile(path)
}

func (s *Shell) list(dir []byte) fs.Result {
	root := s.Mounts != nil && string(dir) == "/"
	d, dir := s.at(dir)
	if d.external != nil {
		return s.mediaList(d.external, dir)
	}
	volume := d.native
	if volume == nil {
		return fs.NoVolume
	}
	if child, blocks := volume.BlockPath(dir); blocks {
		var e fs.HostEntry
		for at := 0; ; {
			next, n := volume.NextBlock(at, child, &e)
			if n == 0 {
				if at == 0 {
					if len(child) != 0 {
						return fs.NotFound
					}
					s.text("(empty)\n")
				}
				return fs.OK
			}
			if e.Mode&fs.HostImage != 0 {
				s.text("image  ")
			} else {
				s.text("disk   ")
			}
			s.number(int(e.Size))
			s.text("  ")
			s.bytes(e.Name[:n])
			s.Put('\n')
			at = next
		}
	}
	number, err := volume.Directory(dir)
	if err == fs.NotDirectory {
		if file, err := volume.Stat(dir); err == fs.OK {
			s.entry(file)
		}
		return fs.OK
	} else if err != fs.OK {
		return err
	}
	entry, ok := volume.Next(number, nil)
	if root {
		s.text("dir  mnt/\n")
	} else if !ok {
		s.text("(empty)\n")
	}
	for ; ok; entry, ok = volume.Next(number, entry.Name) {
		if root && string(entry.Name) == "mnt" {
			continue // accessible on the disk through its UUID
		}
		s.entry(entry)
	}
	return fs.OK
}

func (s *Shell) entry(e fs.Info) {
	if e.Directory {
		s.text("dir  ")
		s.bytes(e.Name)
		s.text("/\n")
		return
	}
	s.number(int(e.Size))
	s.text("  ")
	s.bytes(e.Name)
	s.Put('\n')
}

func (s *Shell) usage(disk []byte) fs.Result {
	d, _ := s.at(disk)
	if m := d.external; m != nil {
		total, free, r := m.Space()
		if r != fs.OK {
			return r
		}
		s.text(m.System())
		s.text("  ")
		s.number(int(total - free))
		s.text(" bytes used, ")
		s.number(int(free >> 10))
		s.text(" KiB free")
		if m.ReadOnly() {
			s.text(" (read-only)")
		}
		s.Put('\n')
		return fs.OK
	}
	volume := d.native
	if volume == nil || !volume.Mounted() {
		return fs.NoVolume
	}
	count, limit, total := volume.Usage()
	s.text("WFS2  ")
	s.number(count)
	s.Put('/')
	s.number(limit)
	s.text(" files, ")
	s.number(int(total))
	s.text(" bytes used, ")
	if free := int(volume.FreeBytes() >> 10); free < 10<<10 {
		s.number(free)
		s.text(" KiB free")
	} else {
		s.number(free >> 10)
		s.text(" MiB free")
	}
	if volume.ReadOnly() {
		s.text(" (read-only)")
	}
	s.Put('\n')
	return fs.OK
}

// rename moves a file into a directory if there is one of the new name.
func (s *Shell) rename(from, to []byte) fs.Result {
	volume, old := s.at(from)
	other, name := s.at(to)
	if volume.missing() || other.missing() {
		return fs.NoVolume
	}
	if volume != other {
		return fs.OtherDisk
	}
	var path [MaxLine]byte
	if volume.directory(name) == fs.OK {
		base := len(old)
		for base > 0 && old[base-1] != '/' {
			base--
		}
		if len(name)+len(old)-base+1 > len(path) {
			return fs.TooDeep
		}
		n := copy(path[:], name)
		if n > 0 && path[n-1] != '/' {
			n += copy(path[n:], "/")
		}
		n += copy(path[n:], old[base:])
		name = path[:n]
		if s.Mounts != nil && string(to) == "/" && string(name) == "mnt" {
			return fs.BadName
		}
		if volume.native != nil && s.protected(volume.native, name) {
			return fs.BadName
		}
	}
	if s.Busy != nil && volume.native != nil && volume.native == s.FS && s.Busy(old) {
		return fs.Busy
	}
	var err fs.Result
	if volume.external != nil {
		err = volume.external.Rename(old, name, false, s.now())
	} else {
		err = volume.native.Rename(old, name)
	}
	if err != fs.OK {
		return err
	}
	if disk, dir := s.at(s.Directory()); disk == volume {
		s.moved(s.cwdLen-len(dir), old, name)
	}
	return fs.OK
}

// SystemCommand lists the exact console operations exposed through /bin/system.
// Both the user program and the kernel check this list.
func SystemCommand(line []byte) bool {
	switch string(line) {
	case "disk", "volume", "net", "ssh", "ssh on", "ssh off", "web", "web on", "web off", "update", "update check", "mem", "ps", "temp", "date", "keyboard", "wifi", "wifi scan":
		return true
	}
	if cmd, args := word(line); string(cmd) == "mole" {
		_, valid := ParseMole(args)
		return valid
	}
	return false
}

// Report identifies commands formatted by the management utility.
// Keep the same vocabulary on a physical terminal and over SSH.
func Report(cmd, arg []byte) bool {
	switch string(cmd) {
	case "machine", "guests":
		return len(arg) == 0 || string(arg) == "--json"
	case "disk", "volume", "update":
		return string(arg) == "--json"
	}
	return false
}

// Run executes one command. The caller has checked that it is a line.
func (s *Shell) Run(line []byte) Action { return s.execute(line) }

func (s *Shell) execute(line []byte) Action {
	s.Failed = false
	cmd, args := word(line)
	if s.Standalone {
		switch string(cmd) {
		case "net", "ping", "nslookup":
			if s.Network != nil {
				break
			}
			fallthrough
		case "wget", "poweroff", "reboot", "mola", "timmy", "start", "ps", "mem", "machine", "guests", "temp", "attach", "kill", "volume", "disk", "log", "logs", "ssh", "web", "mole", "date", "update", "password", "keyboard", "wifi":
			s.fail("unavailable on this board\n")
			return Continue
		}
	}
	name, rest := word(args)
	extra := len(trim(rest)) != 0
	var result fs.Result
	switch string(cmd) {
	case "cd", "ls", "df", "mkdir", "touch", "write", "append", "cat", "rm", "mv":
		var ok bool
		name, rest, ok = pathWord(args)
		if !ok {
			s.fail("error: invalid filename\n")
			return Continue
		}
		extra = len(trim(rest)) != 0
		if len(name) != 0 || string(cmd) == "ls" || string(cmd) == "df" {
			name = Resolve(s.Directory(), name, s.paths[0][:])
			if name == nil {
				s.fail("error: invalid filename\n")
				return Continue
			}
		}
	}
	switch string(cmd) {
	case "pwd":
		if len(name) > 0 {
			s.fail("usage: pwd\n")
		} else {
			s.bytes(s.Directory())
			s.Put('\n')
		}
	case "cd":
		if extra {
			s.fail("usage: cd [DIR]\n")
		} else {
			result = s.cd(name)
		}
	case "":
		return Continue
	case "usb":
		if s.USB == nil {
			s.fail("unavailable on this console\n")
		} else if len(name) != 0 {
			s.fail("usage: usb\n")
		} else {
			s.USB()
		}
	case "net", "ping", "nslookup", "wget":
		dst, more := word(rest)
		if string(cmd) == "net" && len(name) != 0 || string(cmd) != "net" && len(name) == 0 ||
			string(cmd) != "wget" && extra || len(trim(more)) != 0 {
			if s.Standalone {
				s.fail("usage: net, ping HOST or nslookup HOST\n")
			} else {
				s.fail("usage: net, ping HOST, nslookup HOST or wget URL [NAME]\n")
			}
		} else if s.Network == nil {
			s.text("network offline\n")
		} else {
			if len(dst) != 0 {
				dst = Resolve(s.Directory(), dst, s.paths[0][:])
				if dst == nil {
					s.fail("error: invalid filename\n")
					return Continue
				}
			}
			s.Network(cmd, name, dst)
		}
	case "zsh", "start", "attach", "kill", "log", "logs", "mola", "timmy", "ps", "mem", "machine", "guests", "temp",
		"volume", "disk", "ssh", "web", "mole", "date", "update", "password", "keyboard", "wifi", "crash":
		if s.Machine == nil {
			s.fail("unavailable on this console\n")
			return Continue
		}
		// Other machine commands check their own arguments.
		switch string(cmd) {
		case "start", "attach", "kill", "log":
			if len(name) == 0 || extra {
				s.fail("usage: start GUEST, log NAME, attach ID or kill ID\n")
				return Continue
			}
		case "zsh", "mola", "ps", "mem", "temp", "logs":
			if len(name) != 0 {
				s.fail("usage: ")
				s.bytes(cmd)
				s.Put('\n')
				return Continue
			}
		}
		return s.Machine(cmd, args)
	case "ls":
		if extra {
			s.fail("usage: ls [DIR]\n")
			return Continue
		}
		if s.mountDirectory(name) {
			s.Mounts(string(name) == "/mnt/by-uuid")
		} else {
			result = s.list(name)
		}
	case "df":
		if extra {
			s.fail("usage: df [DISK]\n")
			return Continue
		}
		result = s.usage(name)
	case "help", "clear", "poweroff", "reboot":
		if len(name) != 0 {
			s.fail("error: unexpected argument\n")
			return Continue
		}
		switch string(cmd) {
		case "help":
			s.text(fileHelp)
			if !s.Standalone || s.Network != nil {
				s.text(networkHelp)
			}
			if s.USB != nil {
				s.text("  usb                 show USB and keyboard input status\n")
			}
			if s.Standalone {
				s.text("  clear, help\n")
			} else {
				for _, name := range s.Guests {
					if s.HostShell || name == "" {
						continue
					}
					s.text("  ")
					s.text(name)
					for range 20 - len(name) {
						s.Put(' ')
					}
					if name == "mola" {
						s.text("start Debian and use its console (Ctrl-T detaches)\n")
					} else {
						s.text("run a container: timmy run -it IMAGE [COMMAND...]\n")
					}
				}
				s.text(machineHelp)
				if s.Wifi {
					s.text("  wifi [scan]         show the adapter and nearby networks\n")
					if !s.Remote {
						s.text("  wifi join [NAME]    choose a network and type its password\n")
						s.text("  wifi forget         leave the network and remove its key\n")
					}
				}
				if s.HostShell && !s.Remote {
					s.text("  zsh                 return to Zsh for ls -la, pipes and system help\n")
				}
			}
			if s.Find != nil {
				s.text(diskHelp)
			}
			s.text(editingHelp)
		case "clear":
			s.text("\x1b[2J\x1b[H")
		case "poweroff":
			return PowerOff
		case "reboot":
			return Reboot
		}
	case "write", "append":
		if len(name) == 0 {
			s.fail("usage: write NAME [TEXT] or append NAME TEXT\n")
			return Continue
		}
		d, name := s.at(name)
		if d.external != nil {
			result = s.mediaFile(d.external, cmd[0], name, rest)
			break
		}
		volume := d.native
		if volume == nil {
			result = fs.NoVolume
			break
		}
		if volume == s.FS && fs.Setting(name) && cmd[0] == 'w' {
			result = volume.SaveSetting(name, rest)
			break
		}
		result = volume.Write(name, rest, cmd[0] == 'a')
	case "mv":
		dst, more, ok := pathWord(rest)
		if !ok || len(dst) == 0 || len(trim(more)) != 0 {
			s.fail("usage: mv OLD NEW\n")
			return Continue
		}
		dst = Resolve(s.Directory(), dst, s.paths[1][:])
		if dst == nil {
			result = fs.BadName
		} else {
			result = s.rename(name, dst)
		}
	case "cat", "rm", "touch", "mkdir":
		if len(name) == 0 || extra {
			s.fail("usage: ")
			s.bytes(cmd)
			s.text(" NAME\n")
			return Continue
		}
		d, name := s.at(name)
		if d.missing() {
			result = fs.NoVolume
			break
		}
		if cmd[0] == 'r' {
			if cwd, dir := s.at(s.Directory()); cwd == d && len(dir) > 0 && string(dir) == string(name) {
				s.fail("error: current directory, use cd first\n")
				return Continue
			}
		}
		if d.external != nil {
			result = s.mediaFile(d.external, cmd[0], name, nil)
			break
		}
		volume := d.native
		switch cmd[0] {
		case 'c':
			var buf []byte
			buf, result = volume.Read(name)
			if result == fs.OK {
				s.contents(buf, uint64(len(buf)))
			} else if result == fs.TooLarge {
				file, _ := volume.Stat(name)
				s.contents(buf, file.Size)
				result = fs.OK
			}
		case 'r':
			if s.Busy != nil && volume == s.FS && s.Busy(name) {
				result = fs.Busy
				break
			}
			result = volume.Remove(name)
		case 't':
			result = volume.Touch(name)
		case 'm':
			result = volume.MakeDirectory(name)
		}
	default:
		s.fail("unknown command, try help\n")
	}
	if result != fs.OK {
		s.fail("error: ")
		s.text(result.String())
		s.Put('\n')
	}
	return Continue
}
