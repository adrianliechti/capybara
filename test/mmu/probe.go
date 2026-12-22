//go:build ignore

// Cross-compiled unchanged for Linux arm64 and amd64. Runs inside Roomette.
package main

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func mustFault(at *byte, access func()) {
	old := debug.SetPanicOnFault(true)
	defer debug.SetPanicOnFault(old)
	defer func() {
		fault, ok := recover().(interface{ Addr() uintptr })
		if !ok || fault.Addr() != uintptr(unsafe.Pointer(at)) {
			panic("wrong or missing Linux protection fault")
		}
	}()
	access()
}

func mappings() {
	const page = 4096
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	// A private write must break COW, including an atomic store on a
	// clean page. The shared alias must still contain the old value.
	f, err := os.CreateTemp("/tmp", "pages")
	check(err)
	defer os.Remove(f.Name())
	defer f.Close()
	check(f.Truncate(2 * page))
	shared, err := syscall.Mmap(int(f.Fd()), 0, 2*page, rw, syscall.MAP_SHARED)
	check(err)
	defer syscall.Munmap(shared)
	shared[0] = 7
	private, err := syscall.Mmap(int(f.Fd()), 0, 2*page, rw, syscall.MAP_PRIVATE)
	check(err)
	defer syscall.Munmap(private)
	word := (*uint64)(unsafe.Pointer(&private[0]))
	if atomic.LoadUint64(word) != 7 || !atomic.CompareAndSwapUint64(word, 7, 42) || shared[0] != 7 {
		panic("copy-on-write failed")
	}
	copy(private[page-2:], "abcd")
	if string(private[page-2:page+2]) != "abcd" || shared[page] != 0 {
		panic("cross-page private write")
	}
	check(syscall.Mprotect(private[:page], syscall.PROT_READ))
	mustFault(&private[0], func() { private[0] = 23 })
	if private[0] != 42 {
		panic("read-only mapping changed")
	}
	check(syscall.Mprotect(private[:page], syscall.PROT_NONE))
	mustFault(&private[0], func() { shared[1] = private[0] })
	check(syscall.Mprotect(private[:page], rw))
	private[0] = 99
	// Replace the backing at precisely the same virtual address.
	addr := uintptr(unsafe.Pointer(&private[0]))
	got, _, errno := syscall.Syscall6(syscall.SYS_MMAP, addr, page, rw,
		syscall.MAP_FIXED|syscall.MAP_PRIVATE|syscall.MAP_ANON, ^uintptr(0), 0)
	if errno != 0 || got != addr || private[0] != 0 || private[page] != 'c' {
		panic("stale mapping after MAP_FIXED")
	}
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "breakpoint" {
		runtime.Breakpoint()
		return
	}
	// This call exists only in Capybara. A Linux application must always
	// go through Roomette, even if the CPU is executing it directly.
	if _, _, errno := syscall.RawSyscall(0x4342, 0, 0, 0); errno != syscall.ENOSYS {
		panic("Linux syscall escaped the guest")
	}
	mappings()
	// Exchange data across exec and architecture changes in one boot.
	if len(os.Args) == 2 {
		b, err := os.ReadFile("/tmp/arch")
		check(err)
		if string(b) != os.Args[1] {
			panic("wrong previous architecture")
		}
	}
	check(os.WriteFile("/tmp/arch", []byte(runtime.GOARCH), 0600))
	start := time.Now()
	time.Sleep(3 * time.Millisecond)
	if time.Since(start) < 3*time.Millisecond {
		panic("early timer")
	}
	// One page plus three bytes per stride. Each pass visits every byte
	// exactly once. Warm the pages before measuring the loop.
	const size = 1 << 20
	data := make([]byte, size)
	for i := 0; i < size; i += 4096 {
		data[i] = 1
	}
	clear(data)
	var sum uint64
	start = time.Now()
	for pass := 1; pass <= 8; pass++ {
		for i := 0; i < size; i++ {
			j := (i * 4099) & (size - 1)
			data[j] += byte(pass)
			sum += uint64(data[j])
		}
	}
	elapsed := time.Since(start)
	if sum != 120*size || elapsed <= 0 {
		panic("memory checksum or timer")
	}
	fmt.Printf("MMU %s ok checksum=%d elapsed_us=%d\n", runtime.GOARCH, sum, elapsed.Microseconds())
}
