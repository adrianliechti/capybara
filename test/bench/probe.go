//go:build ignore

// Cross-compiled unchanged for Linux arm64 and amd64. Each line times one
// path between a Linux program, Roomette and Capybara.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

// measure repeats f(n) with a growing n until it runs long enough for the
// virtual clock, then prints the fastest of three passes. A step of f
// has the given number of operations.
func measure(name string, unit int, f func(n int)) {
	n, elapsed := 1, time.Duration(0)
	for ; ; n *= 2 {
		start := time.Now()
		f(n)
		if elapsed = time.Since(start); elapsed >= 40*time.Millisecond {
			break
		}
	}
	for range 2 {
		start := time.Now()
		f(n)
		elapsed = min(elapsed, time.Since(start))
	}
	fmt.Printf("BENCH %s %s %d ns\n", runtime.GOARCH, name, elapsed.Nanoseconds()/int64(n*unit))
}

func pipe() (r, w int) {
	var fds [2]int
	check(syscall.Pipe2(fds[:], syscall.O_CLOEXEC))
	return fds[0], fds[1]
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "exit" {
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "echo" {
		var b [1]byte
		for {
			if n, _ := syscall.Read(0, b[:]); n != 1 {
				return
			}
			syscall.Write(1, b[:])
		}
	}
	const page = 4096
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	measure("syscall", 1, func(n int) {
		for range n {
			syscall.RawSyscall(syscall.SYS_GETPPID, 0, 0, 0)
		}
	})
	measure("clock", 1, func(n int) {
		for range n {
			time.Now()
		}
	})
	// First touches of anonymous memory, 256 pages at a time.
	measure("fault", 256, func(n int) {
		for range n {
			b, err := syscall.Mmap(-1, 0, 256*page, rw, syscall.MAP_PRIVATE|syscall.MAP_ANON)
			check(err)
			for i := 0; i < len(b); i += page {
				b[i] = 1
			}
			check(syscall.Munmap(b))
		}
	})
	// Page protection changes, which invalidate cached translations.
	guard, err := syscall.Mmap(-1, 0, page, rw, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	measure("mprotect", 1, func(n int) {
		for range n {
			check(syscall.Mprotect(guard, syscall.PROT_READ))
			check(syscall.Mprotect(guard, rw))
			guard[0]++
		}
	})
	// Two address spaces take turns on the one CPU.
	inR, inW := pipe()
	outR, outW := pipe()
	peer := exec.Command("/proc/self/exe", "echo")
	in, out := os.NewFile(uintptr(inR), "in"), os.NewFile(uintptr(outW), "out")
	peer.Stdin, peer.Stdout = in, out
	check(peer.Start())
	in.Close()
	out.Close()
	measure("switch", 1, func(n int) {
		b := [1]byte{1}
		for range n {
			syscall.Write(inW, b[:])
			if got, err := syscall.Read(outR, b[:]); got != 1 || err != nil {
				panic(err)
			}
		}
	})
	syscall.Close(inW)
	check(peer.Wait())
	measure("spawn", 1, func(n int) {
		for range n {
			check(exec.Command("/proc/self/exe", "exit").Run())
		}
	})
	// Random reads over 32 MiB miss the TLB far more often than the cache
	// of page table entries.
	const words = 32 << 20 / 8
	data := make([]uint64, words)
	for i := range data {
		data[i] = uint64(i*40503+12345) & (words - 1)
	}
	at := uint64(1)
	measure("chase", 1, func(n int) {
		for range n {
			at = *(*uint64)(unsafe.Pointer(&data[(at*2654435761+at)&(words-1)]))
		}
	})
	measure("alu", 1, func(n int) {
		x := at | 1
		for range n {
			x = x*6364136223846793005 + 1442695040888963407
			x ^= x >> 17
		}
		at = x
	})
	if at == 0 {
		fmt.Println("BENCH unreachable")
	}
	fmt.Printf("BENCH %s done\n", runtime.GOARCH)
}
