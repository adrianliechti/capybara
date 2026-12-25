//go:build ignore

package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"

	settings "github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/roomette/vsock"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

// Use Timmy's own crun exec helper. Only a process specification generated
// from the running container crosses this interface, never a shell command.
//
//go:embed exec.sh
var execScript []byte

// Only numeric stream assignments and process IDs go on the manager's
// channel. Shell metacharacters in argv are just data in the JSON on fd 5.
const execManager = `while read -r request id streams <&3; do
    case "$request" in
    exec)
        kwbox vsock open $streams -- /bin/bash /run/kw-lower/timmy-exec "$id" 3>&- &
        ;;
    stop) break ;;
    esac
done
`

func execControl(op, id uintptr, data []byte, size uintptr) (int, uintptr, error) {
	const controlExec = 11
	n, second, errno := syscall.RawSyscall6(sysControl, controlExec, op, id, uintptr(unsafe.Pointer(unsafe.SliceData(data))), size, 0)
	runtime.KeepAlive(data)
	if errno != 0 {
		return 0, 0, errno
	}
	return int(n), second, nil
}

// The foreground process owns the console. The service's launcher borrows
// just its input and output until the exec has finished.
func waitExec() error {
	for {
		n, _, err := execControl(settings.ExecWait, 0, nil, 0)
		if err != nil {
			return errors.New("the container stopped")
		}
		if n > 0 {
			os.Exit(n - 1)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (g *guest) acceptExec(process *specs.Process) {
	var service uintptr
	if g.service != nil {
		service = uintptr(g.service.id)
	}
	var buf [settings.MaxConfig]byte
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-g.ctx.Done():
			return
		case <-tick.C:
		}
		n, id, err := execControl(settings.ExecAccept, service, buf[:], uintptr(len(buf)))
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		line := append([]byte(nil), buf[:n]...)
		go func() {
			out := execOutput(id)
			code, err := g.execute(id, line, *process, out)
			if err != nil {
				fmt.Fprintln(out, "exec:", err)
				code = 125
			}
			execControl(settings.ExecDone, id, nil, uintptr(code))
		}()
	}
}

type execOutput uintptr

func (id execOutput) Write(b []byte) (int, error) {
	var done int
	for len(b) > 0 {
		n, _, err := execControl(settings.ExecOutput, uintptr(id), b, uintptr(len(b)))
		if err != nil {
			return done, err
		}
		if n == 0 {
			time.Sleep(time.Millisecond)
		}
		b = b[n:]
		done += n
	}
	return done, nil
}

func (g *guest) execute(id uintptr, line []byte, process specs.Process, out execOutput) (int, error) {
	var req settings.Exec
	if reason := req.Parse(line, g.service != nil); reason != "" {
		return 0, errors.New(reason)
	}
	process.Args = nil
	for _, arg := range req.Args[:req.Count] {
		process.Args = append(process.Args, string(arg))
	}
	process.Terminal = req.TTY
	process.ConsoleSize = nil
	if req.TTY {
		process.ConsoleSize = &specs.Box{Height: 24, Width: 80}
	}
	spec, err := json.Marshal(process)
	if err != nil {
		return 0, err
	}

	// stdout, stderr, control, stdin and terminal size, in Timmy's order.
	var streams [5]*vsock.Conn
	var listeners [5]*vsock.Listener
	request := fmt.Sprintf("exec %d", id)
	waiting, cancel := context.WithTimeout(g.ctx, 30*time.Second)
	defer cancel()
	for i := range listeners {
		ln, err := g.sockets.Listen(0)
		if err != nil {
			return 0, err
		}
		listeners[i] = ln
		defer ln.Close()
		context.AfterFunc(waiting, func() { ln.Close() })
		request += fmt.Sprintf(" %d=%d", 3+i, ln.Port())
	}
	if _, err := fmt.Fprintln(g.control, request); err != nil {
		return 0, err
	}
	for i, ln := range listeners {
		stream, err := ln.AcceptVsock()
		if err != nil {
			return 0, err
		}
		streams[i] = stream
		defer stream.Close()
	}
	cancel()
	control, input := streams[2], streams[3]
	if _, err := control.Write(append(spec, '\n')); err != nil {
		return 0, err
	}
	ctx, stop := context.WithCancel(g.ctx)
	defer stop()
	go func() {
		defer input.CloseWrite()
		closed := !req.Interactive
		if closed {
			input.CloseWrite()
		}
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		var b [4096]byte
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			// A zero-length poll also tells us about a killed client.
			size := len(b)
			if closed {
				size = 0
			}
			n, _, err := execControl(settings.ExecInput, id, b[:], uintptr(size))
			if err != nil {
				fmt.Fprintln(control, "KILL KILL")
				return
			}
			if n > 0 {
				if !req.TTY {
					for i, ch := range b[:n] {
						if ch == 3 || ch == 4 {
							n = i
							if ch == 3 {
								fmt.Fprintln(control, "KILL INT")
							}
							if ch == 4 {
								closed = true
							}
							break
						}
					}
				}
				if _, err := input.Write(b[:n]); err != nil {
					return
				}
				if closed {
					input.CloseWrite()
				}
			}
		}
	}()
	var copyOut sync.WaitGroup
	for _, stream := range streams[:2] {
		copyOut.Go(func() { io.Copy(out, stream) })
	}
	status, err := bufio.NewReader(control).ReadString('\n')
	if err != nil {
		return 0, err
	}
	var code uint8
	if _, err = fmt.Sscanf(status, "EXIT %d", &code); err != nil {
		return 0, err
	}
	// A daemonized child may hold a descriptor beyond the command's exit.
	timer := time.AfterFunc(2*time.Second, func() { streams[0].Close(); streams[1].Close() })
	defer timer.Stop()
	copyOut.Wait()
	return int(code), nil
}
