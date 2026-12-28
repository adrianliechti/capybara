//go:build ignore

package main

import (
	"encoding/hex"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

const sysGetrandom = 318

// machineCode calls code with a pointer and a count, in AX and BX.
func machineCode(code string) (func(*[2]uint64, int), error) {
	b, err := hex.DecodeString(code)
	if err != nil {
		return nil, err
	}
	mem, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		return nil, err
	}
	copy(mem, b)
	if err := syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		return nil, err
	}
	call := &[1]uintptr{uintptr(unsafe.Pointer(&mem[0]))}
	return *(*func(*[2]uint64, int))(unsafe.Pointer(&call)), nil
}

// bases has threads set the bases of GS and FS themselves, where the CPU has
// instructions for that, and keep them across system calls and interrupts.
func bases() error {
	// mov r8, rax; mov eax, 7; xor ecx, ecx; cpuid; mov [r8], rbx; ret
	cpuid, err := machineCode("4989c0b80700000031c90fa2498918c3")
	if err != nil {
		return err
	}
	var features [2]uint64
	if cpuid(&features, 0); features[0]&1 == 0 {
		return nil
	}
	// rdfsbase rdi; wrgsbase [rax]; wrfsbase [rax+8]; then as often as rbx
	// says getppid, some 2000 turns of a loop, and a look at both. At the end
	// FS is what it was, GS zero, and [rax] has all bits that were wrong.
	hold, err := machineCode(
		"4c8b004c8b48084989c2f3480faec7f3490faed8f3490faed131f6b86e000000" +
			"4d89d40f054d89e2bad0070000ffca75fcf3480faec84c31c04809c6f3480fae" +
			"c04c31c84809c648ffcb75cff3480faed731c0f3480faed8498932c3")
	if err != nil {
		return err
	}
	const threads = 6
	done := make(chan error, threads)
	for i := range uint64(threads) {
		go func() {
			runtime.LockOSThread() // it ends with the goroutine
			// Go's signal handlers want their own FS.
			all := ^uint64(0)
			if errno := call(syscall.SYS_RT_SIGPROCMASK, 0, uintptr(unsafe.Pointer(&all)), 0, 8, 0, 0); errno != 0 {
				done <- errno
				return
			}
			for n := range uint64(20) {
				v := [2]uint64{(i*64 + n + 1) << 32, (i*64 + n + 1) << 20}
				if hold(&v, 2000); v[0] != 0 {
					done <- fmt.Errorf("the base of FS or GS changed by %#x", v[0])
					return
				}
			}
			done <- nil
		}()
	}
	for range threads {
		if err := <-done; err != nil {
			return err
		}
	}
	return nil
}
