//go:build ignore

// A user program that misuses the kernel on request. It takes the place of
// Roomette in the process tests and reads commands from its console.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

func call(n, a, b, c, d, e, f uintptr) syscall.Errno {
	_, _, errno := syscall.RawSyscall6(n, a, b, c, d, e, f)
	return errno
}

// Pointers that no system call may follow.
func hostile() error {
	page, err := syscall.Mmap(-1, 0, 2*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return err
	}
	if err := syscall.Mprotect(page[4096:], syscall.PROT_NONE); err != nil {
		return err
	}
	edge := uintptr(unsafe.Pointer(&page[4096])) - 4
	pointers := []uintptr{
		0, 1, 4096,
		0x40080000, 0x40700000, 0x41fff000, 0x7ffff000, // kernel RAM, identity
		0xffff000000000000, 0xffff000040080000, // ARM64 direct map
		0xffff800000000000, 0xffff800040080000, // AMD64 direct map
		0x7ffffffff000, 0x800000000000, 0xfffffffffffff000, ^uintptr(0),
		edge, // crosses into an inaccessible page
	}
	for _, p := range pointers {
		for name, errno := range map[string]syscall.Errno{
			"write":         call(syscall.SYS_WRITE, 1, p, 64, 0, 0, 0),
			"getrandom":     call(sysGetrandom, p, 64, 0, 0, 0, 0),
			"clock_gettime": call(syscall.SYS_CLOCK_GETTIME, 1, p, 0, 0, 0, 0),
			"futex":         call(syscall.SYS_FUTEX, p, 0, 1, 0, 0, 0),
		} {
			if p == edge && name == "futex" {
				continue // its four bytes are accessible
			}
			if errno == 0 {
				return fmt.Errorf("%s accepted %#x", name, p)
			}
		}
		// Results do not matter, survival does.
		call(syscall.SYS_MUNMAP, p, ^uintptr(0), 0, 0, 0, 0)
		call(syscall.SYS_MPROTECT, p, 1<<62, 7, 0, 0, 0)
		call(syscall.SYS_MMAP, p, 1<<46, 7, 0x32, ^uintptr(0), 0)
		call(syscall.SYS_EPOLL_CTL, 3, 1, 4, p, 0, 0)
		call(0x4342, 1, p, 1<<32, 0, 0, 0)
		call(0x4342, 2, p, p, p, p, 16)
		call(0x4342, 2, 0, 0, 0, p, ^uintptr(0))
		for fd := uintptr(0); fd < 80; fd += 7 {
			call(syscall.SYS_READ, fd|1<<40, p, 64, 0, 0, 0)
			call(syscall.SYS_GETSOCKNAME, fd, p, p, 0, 0, 0)
			call(syscall.SYS_CLOSE, 100+fd, 0, 0, 0, 0, 0)
		}
	}
	for op := range uintptr(5) { // only for the management service
		if errno := call(0x4350, op, 1, 2, 3, 4, 5); errno != syscall.ENOSYS {
			return fmt.Errorf("control call %d: %v", op, errno)
		}
	}
	for n := uintptr(500); n < 2000; n++ {
		if n != 0x4342 && call(n, 1, 2, 3, 4, 5, 6) != syscall.ENOSYS {
			return fmt.Errorf("system call %d exists", n)
		}
	}
	return nil
}

// eat touches memory until the kernel has no more.
func eat() {
	for {
		b, err := syscall.Mmap(-1, 0, 64<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
		if err != nil {
			fmt.Println("mmap:", err)
			return
		}
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
	}
}

func main() {
	secret := make([]byte, 1<<20)
	in := bufio.NewScanner(os.Stdin)
	fmt.Print("probe> ")
	for in.Scan() {
		cmd, arg, _ := strings.Cut(strings.TrimSpace(in.Text()), " ")
		switch cmd {
		case "hostile":
			if err := hostile(); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("survived")
			}
		case "echo":
			fmt.Println(arg)
		case "fill": // every byte of a private buffer
			for i := range secret {
				secret[i] = arg[0]
			}
			fmt.Println("filled")
		case "verify":
			bad := 0
			for _, c := range secret {
				if c != arg[0] {
					bad++
				}
			}
			fmt.Println("changed bytes:", bad)
		case "peek": // must end this program and nothing else
			addr, _ := strconv.ParseUint(arg, 0, 64)
			fmt.Println(*(*byte)(unsafe.Pointer(uintptr(addr))))
		case "eat":
			eat()
		case "work": // a fixed amount, in memory and registers only
			sum := uint32(1)
			for range 1 << 30 {
				sum = sum*1664525 + 1013904223
			}
			fmt.Println("worked", sum)
		case "spin":
			for {
			}
		case "exit":
			code, _ := strconv.Atoi(arg)
			os.Exit(code)
		}
		fmt.Print("probe> ")
	}
}
