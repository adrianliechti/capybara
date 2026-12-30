//go:build ignore

// Run the same Linux executable on Capybara and Linux. Time a full
// fork, exec and wait separately from the cost of a small system call.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func child() {
	cmd := exec.Command("/proc/self/exe", "child")
	cmd.Env = []string{"GOMAXPROCS=1"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	check(cmd.Run())
}

func launch(mib int) {
	var buf []byte
	if mib > 0 {
		var err error
		buf, err = syscall.Mmap(-1, 0, mib<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		check(err)
		for i := 0; i < len(buf); i += 4096 {
			buf[i] = byte(i/4096%251 + 1)
		}
	}
	child() // warm up the executable and the parent's runtime
	const rounds = 20
	start := time.Now()
	for range rounds {
		child()
	}
	elapsed := time.Since(start)
	for i := 0; i < len(buf); i += 4096 {
		if buf[i] != byte(i/4096%251+1) {
			panic("parent page changed")
		}
	}
	if mib > 0 {
		check(syscall.Munmap(buf))
	}
	fmt.Printf("launch with %d MiB extra, %d children in %.6f s, %.3f ms/child\n",
		mib, rounds, elapsed.Seconds(), float64(elapsed)/float64(rounds*time.Millisecond))
}

// Use the raw kernel ABI, including for the clock. F_SETFD changes
// a per-descriptor flag. Give each worker its own descriptor so
// two concurrent updates cannot undo one another.
func calls(name string, workers, rounds int) {
	if name == "umask" {
		// All workers exchange the same mask. Restore it after they finish.
		previous := syscall.Umask(0022)
		defer syscall.Umask(previous)
	}
	pid, parent := uintptr(os.Getpid()), uintptr(os.Getppid())
	begin := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	for range workers {
		// Each pipe also has an independent open description, so
		// changing O_NONBLOCK cannot affect a different worker.
		var pair [2]int
		check(syscall.Pipe2(pair[:], 0))
		fd := pair[0]
		defer syscall.Close(fd)
		defer syscall.Close(pair[1])
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ready.Done()
			<-begin
			switch name {
			case "getpid", "getppid":
				number, want := uintptr(syscall.SYS_GETPID), pid
				if name == "getppid" {
					number, want = syscall.SYS_GETPPID, parent
				}
				for range rounds {
					n, _, e := syscall.RawSyscall(number, 0, 0, 0)
					if e != 0 || n != want {
						panic("wrong process ID")
					}
				}
			case "clock_gettime":
				var ts syscall.Timespec
				for range rounds {
					n, _, e := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&ts)), 0)
					if e != 0 || n != 0 || ts.Nsec < 0 || ts.Nsec >= 1e9 {
						panic("bad monotonic clock")
					}
				}
			case "umask":
				for i := range rounds {
					mask := uintptr(0022)
					if i&1 != 0 {
						mask = 0077
					}
					n, _, e := syscall.RawSyscall(syscall.SYS_UMASK, mask, 0, 0)
					if e != 0 || n != 0022 && n != 0077 {
						panic("bad file mode mask")
					}
				}
			case "F_SETFL":
				for i := range rounds {
					flags := uintptr(i&1) * syscall.O_NONBLOCK
					n, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_SETFL, flags)
					if e != 0 || n != 0 {
						panic("bad status flags")
					}
				}
				n, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
				if e != 0 || n&syscall.O_NONBLOCK == 0 {
					panic("lost status flags")
				}
			case "F_GETFD", "F_SETFD":
				cmd := uintptr(syscall.F_GETFD)
				if name == "F_SETFD" {
					cmd = syscall.F_SETFD
				}
				for i := range rounds {
					n, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), cmd, uintptr(i&1))
					if e != 0 || n != 0 {
						panic("bad descriptor flags")
					}
				}
				if cmd == syscall.F_SETFD {
					n, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
					if e != 0 || n != syscall.FD_CLOEXEC {
						panic("lost descriptor flags")
					}
				}
			default:
				panic("unknown system call benchmark: " + name)
			}
			done.Done()
		}()
	}
	ready.Wait()
	start := time.Now()
	close(begin)
	done.Wait()
	elapsed := time.Since(start).Seconds()
	fmt.Printf("%s x%d, %d verified calls in %.6f s, %.0f/s\n",
		name, workers, rounds*workers, elapsed, float64(rounds*workers)/elapsed)
}

// Set by make bench-scale SCALE_CALL=... for a longer run of one call.
var singleCall string

func main() {
	if len(os.Args) == 2 && os.Args[1] == "child" {
		return
	}
	if singleCall == "" {
		for _, mib := range []int{0, 16, 64, 128} {
			launch(mib)
		}
	}
	for workers := 1; workers <= min(runtime.NumCPU(), 8); workers *= 2 {
		if singleCall != "" {
			calls(singleCall, workers, 3_000_000)
			continue
		}
		for _, name := range []string{"getpid", "getppid", "clock_gettime", "F_GETFD", "F_SETFD", "F_SETFL", "umask"} {
			calls(name, workers, 300_000)
		}
	}
	fmt.Println("all launches and calls verified")
}
