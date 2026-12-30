//go:build ignore

// The SSH service and the password prompt share the kernel's private
// control call. Both run as ordinary user processes.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	hostfs "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/hostboot"
	"github.com/adrianliechti/capybara/internal/password"
	"github.com/adrianliechti/capybara/internal/recovery"
	cmdshell "github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/status"
	"golang.org/x/term"
)

const (
	sysControl     = 0x4350
	controlResolve = 0
	controlRun     = 1
	controlRead    = 2
	controlWrite   = 3
	controlState   = 4
	controlEvents  = 13
)

func control(op, a uintptr, p []byte, b uintptr, q []byte) (int, uint64, error) {
	var pp, qp unsafe.Pointer
	if len(p) > 0 {
		pp = unsafe.Pointer(&p[0])
	}
	if len(q) > 0 {
		qp = unsafe.Pointer(&q[0])
	}
	var n, second uintptr
	var errno syscall.Errno
	switch op {
	case controlResolve:
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(pp), uintptr(len(p)), 0, 0, 0)
	case controlUpdateStep:
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(qp), uintptr(len(q)), 0, 0, 0)
	case controlRun:
		n, second, errno = syscall.RawSyscall6(sysControl, op, uintptr(pp), uintptr(len(p)), uintptr(qp), uintptr(len(q)), a)
	case controlRead:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, b, uintptr(qp), uintptr(len(q)), uintptr(pp))
	case controlWrite:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, uintptr(pp), uintptr(len(p)), 0, uintptr(qp))
	case controlState, controlEvents:
		n, second, errno = syscall.RawSyscall6(sysControl, op, a, uintptr(qp), uintptr(len(q)), 0, 0)
	}
	if errno != 0 {
		return 0, 0, errno
	}
	return int(n), uint64(second), nil
}

func shell(line string) (string, error) {
	out := make([]byte, 64<<10)
	n, _, err := control(controlRun, 0, []byte(line), 0, out)
	return string(out[:n]), err
}

func shellAt(line, cwd string) (string, string, error) {
	if len(cwd) >= hostfs.HostPath || strings.IndexByte(cwd, 0) >= 0 {
		return "", cwd, syscall.EINVAL
	}
	dir := make([]byte, hostfs.HostPath)
	copy(dir, cwd)
	out := make([]byte, 64<<10)
	n, status, err := control(controlRun, uintptr(unsafe.Pointer(&dir[0])), []byte(line), 0, out)
	runtime.KeepAlive(dir)
	// Firmware checks and writes may take minutes on SD cards. Let the
	// transport answer keepalives and serve other channels between chunks.
	for status == 2 && err == nil {
		runtime.Gosched()
		n, status, err = control(controlUpdateStep, 0, nil, 0, out)
	}
	if err != nil {
		return "", cwd, err
	}
	if status != 0 {
		err = console.ErrCommand
	}
	return string(out[:n]), string(dir[:bytes.IndexByte(dir, 0)]), err
}

// quiet runs a command that says nothing if it succeeds.
func quiet(line string) error {
	out, err := shell(line)
	if err == nil && out != "" {
		err = errors.New(strings.TrimSpace(out))
	}
	return err
}

func state(what int) ([]byte, error) {
	b := make([]byte, 64<<10)
	n, _, err := control(controlState, uintptr(what), nil, 0, b)
	return b[:n], err
}

func inspect(line string) (string, bool, error) {
	args := strings.Fields(line)
	if len(args) == 0 || len(args) > 2 || !cmdshell.Report([]byte(args[0]), []byte(strings.Join(args[1:], " "))) {
		return "", false, nil
	}
	src := status.Source{State: state, Files: files.Control, Update: func() (any, error) { return readVersions() }}
	out, err := src.Report(args[0], len(args) == 2)
	return out, true, err
}

// networkCommand runs the shell commands that wait for an answer from the
// network. The kernel's shell would make this service wait for itself.
func networkCommand(ctx context.Context, line string) (string, bool, error) {
	args := strings.Fields(line)
	if len(args) == 0 || args[0] != "ping" && args[0] != "nslookup" && args[0] != "wget" {
		return "", false, nil
	}
	if len(args) != 2 {
		return "usage: ping HOST, nslookup HOST or wget URL, which saves no file on this console\n", true, console.ErrCommand
	}
	var out bytes.Buffer
	err := command(ctx, &out, args[0], args[1])
	if err != nil {
		fmt.Fprintf(&out, "%s: %v\n", args[0], err)
		err = console.ErrCommand
	}
	b := []byte{}
	for _, ch := range out.Bytes() { // like putRemote in the kernel
		if ch == '\n' || ch == '\t' || ch >= 32 && ch < 127 {
			b = append(b, ch)
		} else if ch != '\r' {
			b = append(b, '.')
		}
	}
	if len(b) == 0 || b[len(b)-1] != '\n' {
		b = append(b, '\n')
	}
	return string(b), true, err
}

// right checks a password. The record can change while the service runs.
func right(text string) bool {
	record, err := shell("cat " + password.File)
	return err == nil && password.Check(record, text)
}

func keyboard() (k password.Keyboard, err error) {
	b, err := state(0)
	if err == nil {
		err = json.Unmarshal(b, &struct{ Keyboard *password.Keyboard }{&k})
	}
	return k, err
}

func wireless() (w password.Wireless, err error) {
	b, err := state(0)
	if err == nil {
		err = json.Unmarshal(b, &struct{ Wifi *password.Wireless }{&w})
	}
	return w, err
}

// controlCopy returns a private file descriptor for an import or an export
// snapshot. The kernel frees unfinished transfers even if sshd exits.
const controlCopy = 5

func copyFile(name string, op uintptr, size int64) (*os.File, error) {
	b := append([]byte(name), 0)
	fd, _, errno := syscall.RawSyscall6(sysControl, controlCopy, op, uintptr(unsafe.Pointer(&b[0])), uintptr(size), 0, 0)
	runtime.KeepAlive(b)
	if errno != 0 {
		return nil, &os.PathError{Op: "transfer", Path: name, Err: errno}
	}
	return os.NewFile(fd, name), nil
}

func stageVolume(name string, image bool, size int64) (*os.File, error) {
	if image {
		return copyFile(name, hostfs.CopyImage, size)
	}
	return copyFile(name, hostfs.CopyDisk, size)
}

func publishVolume(f *os.File) error {
	_, _, errno := syscall.RawSyscall6(sysControl, controlCopy, hostfs.CopyPublish, f.Fd(), 0, 0, 0)
	runtime.KeepAlive(f)
	if errno != 0 {
		return errno
	}
	return nil
}

func openVolume(name string, snapshot bool) (*os.File, error) {
	if snapshot {
		return copyFile(name, hostfs.CopySnapshot, 0)
	}
	return os.Open("/dev/volume/" + name)
}

// Keep the overview short enough for a physical 80-column console.
// The same lists are used to populate /bin in the kernel.
func hostHelp() {
	list := func(names []string) {
		sorted := slices.Clone(names)
		slices.Sort(sorted)
		line := ""
		for _, name := range sorted {
			if len(line)+len(name)+2 > 76 {
				fmt.Println("  " + line)
				line = ""
			}
			if line != "" {
				line += "  "
			}
			line += name
		}
		fmt.Println("  " + line)
	}
	fmt.Println("Capybara host shell (Zsh)")
	fmt.Println("  ls -la          list all files here, including hidden files")
	fmt.Println("  ls /bin         list installed commands")
	fmt.Println("  enable          list Zsh builtins, including cd, pwd, echo and printf")
	fmt.Println("  whence -a NAME  show which command runs")
	fmt.Println("\nCore utilities (uutils)")
	list(hostboot.Applets[:])
	fmt.Println("\nShell and other tools")
	list(hostboot.Names[1:])
	fmt.Println("\nHost management")
	available := func(name string) bool {
		_, err := os.Stat("/bin/" + name)
		return err == nil
	}
	if available("mola") {
		fmt.Println("  mola            open a Debian console")
	}
	if available("timmy") {
		fmt.Println("  timmy           run containers, e.g. timmy run -it alpine sh")
	}
	fmt.Println("  system help     disk, volume, net, ssh, nfs, web, update, machine, guests,")
	fmt.Println("                  logs, ps, mem, temp, date and keyboard")
	fmt.Println("\nConsole")
	fmt.Println("  Pi overview     exit or Ctrl-D, then type to start again")
	fmt.Println("  Pi recovery     F2 at the overview or Ctrl-] in Zsh, then zsh to return")
	fmt.Println("  SSH overview    ssh console@HOST")
	fmt.Println("  SSH recovery    ssh -t root@HOST console")
}

func runLauncher(name string, args []string) error {
	if name == "mola" && len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Println("Usage: mola\nOpen Debian. Type exit to shut it down or press Ctrl-T to detach.")
		return nil
	}
	line, err := console.LaunchLine(name, args)
	if err != nil {
		return err
	}
	buf := make([]byte, 64<<10)
	n, status, err := control(controlRun, 0, []byte(line), 0, buf)
	if err != nil {
		return err
	}
	if status == 1 {
		_, _ = os.Stderr.Write(buf[:n])
		return console.ErrCommand
	}
	if _, err := os.Stdout.Write(buf[:n]); err != nil || status == 0 {
		return err
	}
	if status < 3 {
		return syscall.EINVAL
	}
	fd := int(os.Stdin.Fd())
	tty := term.IsTerminal(fd)
	var out, diagnostics io.Writer = os.Stdout, os.Stderr
	if tty {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer term.Restore(fd, old)
		if term.IsTerminal(1) {
			out = console.TerminalOutput(os.Stdout)
		}
		if term.IsTerminal(2) {
			diagnostics = console.TerminalOutput(os.Stderr)
			fmt.Fprintln(diagnostics, "Ctrl-T to detach.")
		}
	}
	c := console.Remote{Send: sendSSH, Show: func(ctx context.Context, t console.Target, w io.Writer) error {
		return showGuest(ctx, t, w, diagnostics)
	}}
	err = c.Follow(context.Background(), status-2, line, os.Stdin, out, tty)
	if err == nil && tty {
		fmt.Fprintln(diagnostics, "\nDetached.")
	}
	return err
}

// The native shell invokes this entry point in the already bundled
// management tool. All output and errors use the caller's descriptors.
func runSystem(args []string) error {
	const help = "Usage: system COMMAND [OPTION]\n" +
		"  disk, volume         show storage and mounted filesystems\n" +
		"  net                  show DHCP settings and traffic counters\n" +
		"  ssh [on|off]         show or change the SSH and SFTP service\n" +
		"  nfs [on|off]         show, start or stop NFSv4.2 on TCP 2049\n" +
		"  nfs add NAME /DIR CLIENT  share read-write with an IP, CIDR or '*'\n" +
		"  nfs add / CLIENT     share the host including mounted disks\n" +
		"  nfs remove NAME      revoke an export\n" +
		"  web [on|off]         show or change the web console\n" +
		"  update [check]       show versions or verify a staged package\n" +
		"  logs [-n COUNT]      show events from this boot or the last COUNT entries\n" +
		"  machine, guests      host and guest inventory\n" +
		"  ps, mem, temp        processes, memory and temperature\n" +
		"  date, keyboard       clock and keyboard status\n" +
		"  wifi [scan]          status or last scan on a Wi-Fi-enabled Pi\n" +
		"  --json               after disk, volume, net, machine, guests or update\n"
	if len(args) == 0 || len(args) == 1 && (args[0] == "--help" || args[0] == "help" || args[0] == "-h") {
		_, err := fmt.Print(help)
		return err
	}
	if args[0] == "logs" {
		count := ^uintptr(0)
		if len(args) != 1 {
			const usage = "usage: system logs [-n COUNT]"
			if len(args) != 3 || args[1] != "-n" {
				return errors.New(usage)
			}
			n, err := strconv.ParseUint(args[2], 10, 64)
			if err != nil {
				return errors.New(usage)
			}
			count = uintptr(n)
		}
		buf := make([]byte, recovery.EventBytes)
		n, _, err := control(controlEvents, count, nil, 0, buf)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(buf[:n])
		return err
	}
	if len(args) > 2 && args[0] != "nfs" {
		return errors.New(strings.TrimSpace(help))
	}
	for i, arg := range args {
		if i == 3 && len(args) == 5 && args[0] == "nfs" && args[1] == "add" && strings.HasPrefix(arg, "/") && strings.Contains(arg, " ") && !strings.ContainsAny(arg, "\"\t\r\n") {
			args[i] = "\"" + arg + "\""
			continue
		}
		if len(arg) == 0 || strings.ContainsAny(arg, " \t\r\n") {
			return errors.New(strings.TrimSpace(help))
		}
	}
	line := strings.Join(args, " ")
	if line == "net --json" {
		text, _, err := inspect("machine --json")
		if err != nil {
			return err
		}
		var m struct{ Network json.RawMessage }
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			return err
		}
		_, err = fmt.Println(string(m.Network))
		return err
	}
	if out, ok, err := inspect(line); ok {
		if err != nil {
			return err
		}
		_, err = fmt.Print(out)
		return err
	}
	if !cmdshell.SystemCommand([]byte(line)) {
		return errors.New(strings.TrimSpace(help))
	}
	out, _, err := shellAt(line, "/")
	// The original console suggests commands at its own prompt.
	out = strings.NewReplacer("with ssh on.", "with system ssh on.", "with web on.", "with system web on.", "Type ssh for", "Type system ssh for", "Type web for", "Type system web for",
		"Use nfs on to start.", "Use system nfs on to start.", "Use nfs add ", "Use system nfs add ",
		"with nfs on first.", "with system nfs on first.", "with nfs off and nfs on.", "with system nfs off and system nfs on.",
		"or log webd for errors.", "or return to the console for logs.", "or log sshd for errors.", "or return to the console for logs.",
		"with the command password.", "with password on the management console.",
		"(update check to verify, reboot to install)", "(system update check to verify)").Replace(out)
	if err != nil {
		if out != "" {
			return errors.New(strings.TrimSpace(out))
		}
		return err
	}
	_, err = fmt.Print(out)
	return err
}
