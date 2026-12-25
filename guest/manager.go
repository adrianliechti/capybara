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
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	hostfs "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/password"
	cmdshell "github.com/adrianliechti/capybara/internal/shell"
	"github.com/adrianliechti/capybara/internal/status"
)

const (
	sysControl     = 0x4350
	controlResolve = 0
	controlRun     = 1
	controlRead    = 2
	controlWrite   = 3
	controlState   = 4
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
	case controlState:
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
