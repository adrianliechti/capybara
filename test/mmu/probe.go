//go:build ignore

// Cross-compiled unchanged for Linux arm64 and amd64. Runs inside Roomette.
package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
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

// tags reaches fresh pages through addresses with a tag in their top byte,
// which ARM64 ignores.
func tags() {
	if runtime.GOARCH != "arm64" {
		return
	}
	const size, tag = 1 << 20, 0x5a << 56
	data, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(data)
	base := uint64(uintptr(unsafe.Pointer(&data[0]))) | tag
	at := func(i int) *uint64 {
		p := base + uint64(i)
		return *(**uint64)(unsafe.Pointer(&p))
	}
	for i := 0; i < size; i += 8 {
		*at(i) = uint64(i)
	}
	for i := 0; i < size; i += 8 {
		if *at(i) != uint64(i) || data[i] != byte(i) || data[i+1] != byte(i>>8) {
			panic("tagged address")
		}
	}
}

//go:linkname nanotime runtime.nanotime
func nanotime() int64

// counterInstructions runs RDTSC and RDTSCP with known values in all other
// registers, in the middle and across the end of a page.
func counterInstructions() {
	const page = 4096
	code, err := syscall.Mmap(-1, 0, 3*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(code)
	// AX has the address of regs. Exchange all registers but SP with it, read
	// the counter and exchange them again.
	var swap []byte
	for i := 1; i < 16; i++ { // XCHG [base+8*i], register i, with the base in RAX
		if i != 4 {
			swap = append(swap, byte(0x48|i>>3<<2), 0x87, byte(0x40|i&7<<3), byte(8*i))
		}
	}
	build := func(at int, read ...byte) *[3]uintptr {
		b := append([]byte{}, swap...)
		b = append(b, 0x50)    // PUSH RAX
		b = append(b, read...) // changes AX, DX and maybe CX
		// XCHG RAX, [RSP] and POP RCX would lose CX, so store the result by RAX.
		b = append(b, 0x48, 0x87, 0x04, 0x24) // XCHG [RSP], RAX
		b = append(b, 0x8f, 0x00)             // POP [RAX]
		b = append(b, swap...)
		b = append(b, 0xc3)
		start := at - len(swap) - 1
		copy(code[start:], b)
		return &[3]uintptr{uintptr(unsafe.Pointer(&code[start]))}
	}
	calls := []*[3]uintptr{
		build(1000, 0x0f, 0x31), build(2000, 0x0f, 0x01, 0xf9),
		build(page-1, 0x0f, 0x31), build(2*page-2, 0x0f, 0x01, 0xf9), build(2*page+1000, 0x0f, 0x31),
	}
	check(syscall.Mprotect(code, syscall.PROT_READ|syscall.PROT_EXEC))
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	all, old := ^uint64(0), uint64(0)
	mask := func(set, was *uint64) {
		if _, _, errno := syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, 2, uintptr(unsafe.Pointer(set)), uintptr(unsafe.Pointer(was)), 8, 0, 0); errno != 0 {
			panic(errno)
		}
	}
	last := uint64(0)
	for round := range 200 {
		for n, call := range calls {
			var regs [16]uint64
			for i := range regs {
				regs[i] = 0xa5a5_0000_0000 + uint64(i)
			}
			mask(&all, &old)
			(*(*func(*[16]uint64))(unsafe.Pointer(&call)))(&regs)
			mask(&old, nil)
			now := regs[2]<<32 | regs[0]
			for i, value := range regs {
				want := 0xa5a5_0000_0000 + uint64(i)
				if i == 1 && (n == 1 || n == 3) {
					want = 0 // the CPU's number
				}
				if i != 0 && i != 2 && value != want {
					panic(fmt.Sprintf("counter read %d in round %d left %#x in register %d", n, round, value, i))
				}
			}
			if regs[0]>>32 != 0 || regs[2]>>32 != 0 || now <= last {
				panic(fmt.Sprintf("the counter went from %d to %d", last, now))
			}
			last = now
		}
	}
}

// sameCPU asks what the CPU is while the program computes and while it calls
// Linux. Roomette runs the one directly and translates the other, if it can,
// and neither may show.
func sameCPU() {
	code, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(code)
	copy(code, []byte{
		0x49, 0x89, 0xc1, // MOV R9, RAX: the argument
		0x41, 0x8b, 0x01, 0x41, 0x8b, 0x49, 0x04, // EAX and ECX from it
		0x0f, 0xa2, // CPUID
		0x41, 0x89, 0x01, 0x41, 0x89, 0x59, 0x04, 0x41, 0x89, 0x49, 0x08, 0x41, 0x89, 0x51, 0x0c,
		0xc3,
	})
	check(syscall.Mprotect(code, syscall.PROT_READ|syscall.PROT_EXEC))
	pc := uintptr(unsafe.Pointer(&code[0]))
	fn := &pc
	ask := *(*func(*[4]uint32))(unsafe.Pointer(&fn))
	leaves := [][2]uint32{{0, 0}, {1, 0}, {7, 0}, {0xd, 0}, {0xd, 1}, {0xd, 2}, {0x80000000, 0}, {0x80000001, 0}}
	look := func() (all [8][4]uint32) {
		for i, leaf := range leaves {
			all[i] = [4]uint32{leaf[0], leaf[1]}
			ask(&all[i])
		}
		all[1][1] &= 0xffffff // the number of the CPU that it runs on
		return all
	}
	first := look()
	x := uint64(1)
	for range 4 {
		for range 3_000_000 {
			x = x*6364136223846793005 + 1442695040888963407
		}
		if now := look(); now != first {
			panic(fmt.Sprintf("the CPU changed from %x to %x after code that computes", first, now))
		}
		for range 3000 {
			syscall.RawSyscall(syscall.SYS_GETPPID, 0, 0, 0)
		}
		if now := look(); now != first {
			panic(fmt.Sprintf("the CPU changed from %x to %x after system calls", first, now))
		}
	}
	if x == 0 {
		panic("no result")
	}
}

// counterRegisters reads the counter into each register while all others hold
// a known value. Capybara answers these reads in its exception handler.
func counterRegisters() {
	const size = 4096
	code, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	var words []uint32
	add := func(w ...uint32) { words = append(words, w...) }
	// STR and LDR of a register at an offset in words of 8 bytes from a base.
	const store, load, sp = 0xf9000000, 0xf9400000, 31
	at := func(op, reg, base, slot int) uint32 { return uint32(op | slot<<10 | base<<5 | reg) }
	const slots = 32
	var entry [31]int
	for target := range entry {
		entry[target] = len(words) * 4
		add(0xd10803ff) // SUB $512, SP
		for i := range 31 {
			add(at(store, i, sp, slots+i))
		}
		for i := range 31 {
			add(0xd2800000 | uint32(0xa500+i)<<5 | uint32(i)) // MOVZ
		}
		add(0xd53be040 | uint32(target)) // MRS CNTVCT_EL0
		for i := range 31 {
			add(at(store, i, sp, i))
		}
		add(at(load, 0, sp, slots)) // the argument
		for i := range 31 {
			add(at(load, 1, sp, i), at(store, 1, 0, i))
		}
		for i := range 31 {
			add(at(load, i, sp, slots+i))
		}
		add(0x910803ff, 0xd65f03c0) // ADD $512, SP and RET
	}
	need := len(words) * 4
	if need > size {
		check(syscall.Munmap(code))
		code, err = syscall.Mmap(-1, 0, (need+size-1)&^(size-1), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		check(err)
	}
	copy(code, unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), need))
	check(syscall.Mprotect(code, syscall.PROT_READ|syscall.PROT_EXEC))

	// A signal must not find Go's own registers changed.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	all, old := ^uint64(0), uint64(0)
	mask := func(set, was *uint64) {
		if _, _, errno := syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, 2, uintptr(unsafe.Pointer(set)), uintptr(unsafe.Pointer(was)), 8, 0, 0); errno != 0 {
			panic(errno)
		}
	}
	mask(&all, &old)
	var seen [31][31]uint64
	for target := range seen {
		pc := uintptr(unsafe.Pointer(&code[entry[target]]))
		fn := &pc
		(*(*func(*[31]uint64))(unsafe.Pointer(&fn)))(&seen[target])
	}
	mask(&old, nil)
	last := uint64(0)
	for target, regs := range seen {
		for i, value := range regs {
			if i != target && value != uint64(0xa500+i) {
				panic(fmt.Sprintf("a read of the counter into X%d changed X%d to %#x", target, i, value))
			}
		}
		if regs[target] < last || regs[target] == uint64(0xa500+target) {
			panic(fmt.Sprintf("the counter in X%d went from %d to %d", target, last, regs[target]))
		}
		last = regs[target]
	}
	check(syscall.Munmap(code))
}

// Linux and its programs count the same nanoseconds. The vDSO reads the
// CPU's counter, the system call asks the kernel.
func clocks() {
	for range 2000 {
		before := nanotime()
		var ts syscall.Timespec
		if _, _, errno := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
			panic(errno)
		}
		if after := nanotime(); before > ts.Nano() || ts.Nano() > after {
			panic(fmt.Sprintf("clock went from %d to %d to %d", before, ts.Nano(), after))
		}
	}
}

const peers = 20

// peer runs in a separate process, on the parent's pages. Its commands name
// the value that it has to find in them.
func peer(id int) {
	shared, err := syscall.Mmap(3, 0, 2*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	private := make([]byte, 4096)
	var b [1]byte
	for round := byte(0); ; round++ {
		if n, _ := os.Stdin.Read(b[:]); n != 1 {
			return
		}
		if shared[0] != b[0] || shared[4096+id] != b[0] || private[id] != round {
			panic(fmt.Sprintf("peer %d round %d sees %d, %d and %d", id, round, shared[0], shared[4096+id], private[id]))
		}
		private[id]++
		shared[4096+id] = ^b[0]
		os.Stdout.Write(b[:])
	}
}

// More processes than there are cached address spaces take turns. Linux
// takes pages away from all of them while none is running.
func processes() {
	f, err := os.CreateTemp("/tmp", "peers")
	check(err)
	defer os.Remove(f.Name())
	defer f.Close()
	check(f.Truncate(2 * 4096))
	shared, err := syscall.Mmap(int(f.Fd()), 0, 2*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	defer syscall.Munmap(shared)
	type process struct {
		*exec.Cmd
		in  io.WriteCloser
		out io.ReadCloser
	}
	var list [peers]process
	for i := range list {
		p := &list[i]
		p.Cmd = exec.Command("/proc/self/exe", "peer", strconv.Itoa(i))
		p.ExtraFiles, p.Stderr = []*os.File{f}, os.Stderr
		p.in, err = p.StdinPipe()
		check(err)
		p.out, err = p.StdoutPipe()
		check(err)
		check(p.Start())
	}
	for round := range byte(6) {
		value := round + 1
		if round%2 == 0 {
			// New pages of the file, at the same addresses, are zero.
			check(f.Truncate(0))
			check(f.Truncate(2 * 4096))
			value = 0
		} else {
			for i := range shared {
				shared[i] = value
			}
		}
		for i := range list {
			b := [1]byte{value}
			_, err := list[i].in.Write(b[:])
			check(err)
			if _, err := io.ReadFull(list[i].out, b[:]); err != nil || shared[4096+i] != ^value {
				panic(fmt.Sprintf("peer %d wrote %d: %v", i, shared[4096+i], err))
			}
		}
	}
	for i := range list {
		check(list[i].in.Close())
		check(list[i].Wait())
	}
}

// machineCode calls code with a pointer and a count, in AX and BX.
func machineCode(code []byte) func(*[6]uint64, int) {
	mem, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	copy(mem, code)
	check(syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_EXEC))
	call := &[1]uintptr{uintptr(unsafe.Pointer(&mem[0]))}
	return *(*func(*[6]uint64, int))(unsafe.Pointer(&call))
}

// idleVectors computes with the x87 and AVX registers in their initial state,
// which XSAVE notes in its image.
func idleVectors() {
	spin := machineCode([]byte{
		0xdb, 0xe3, 0xc5, 0xf8, 0x77, // FNINIT; VZEROUPPER
		0x48, 0xff, 0xcb, 0x75, 0xfb, 0xc3, // DEC RBX; JNZ; RET
	})
	for start := time.Now(); time.Since(start) < time.Second; {
		spin(nil, 1<<22)
	}
}

// vectors keeps values in these registers while such a process takes turns.
func vectors() {
	hold := machineCode([]byte{
		0xdb, 0xe3, 0xd9, 0xe8, 0xd9, 0xeb, // FNINIT; FLD1; FLDPI
		0xc5, 0xf5, 0x76, 0xc9, // VPCMPEQD YMM1, YMM1, YMM1
		0x48, 0xff, 0xcb, 0x75, 0xfb, // DEC RBX; JNZ
		0xc5, 0xfe, 0x7f, 0x08, 0xdd, 0x58, 0x20, 0xdd, 0x58, 0x28, // store all three
		0xc5, 0xf8, 0x77, 0xc3, // VZEROUPPER; RET
	})
	other := exec.Command("/proc/self/exe", "idle")
	other.Stderr = os.Stderr
	check(other.Start())
	for start := time.Now(); time.Since(start) < time.Second; {
		got := new([6]uint64)
		hold(got, 1<<22)
		if want := [6]uint64{^uint64(0), ^uint64(0), ^uint64(0), ^uint64(0), 0x400921fb54442d18, 0x3ff0000000000000}; *got != want {
			panic(fmt.Sprintf("vector registers changed to %#x", *got))
		}
	}
	check(other.Wait())
}

// systemCalls checks that a program finds all registers, the flags and the
// vectors as they were after each of many system calls, with RIP in RCX and
// the flags in R11: they return to it in more than one way.
func systemCalls() {
	// It gives twelve registers other values, sets the carry flag, calls
	// getppid, and collects what differs in [rax+40]. YMM9 and pi, which it
	// loads at first, go to [rax] and [rax+32] at the end.
	code, err := hex.DecodeString(
		"55415641574883ec204889042448895c240848c744241000000000dbe3d9ebc4" +
			"413576c9c5f576c9bb11000000bd2200000041bc3300000041bd4400000041be" +
			"5500000041bf66000000bf77000000be88000000ba9900000041b8aa00000041" +
			"b9bb00000041bacc000000b86e000000f90f054c89d89c415b4c31d825d50800" +
			"0049f7d34183e3014c09d84c8d1de1ffffff4c31d94809c8488d0c2b4c01e14c" +
			"01e94c01f14c01f94801f94801f14801d14c01c14c01c94c01d14881e92e0500" +
			"004809c8480944241048ff4c24080f8554ffffff488b0424c535dbc9c57e7f08" +
			"dd5820488b4c241048894828c5f877c4410057ff4883c420415f415e5dc3")
	check(err)
	// Linux does not have the call that Capybara has for Roomette, and leaves
	// the registers alone in it, too.
	private := bytes.Replace(code, []byte{0xb8, 110, 0, 0, 0}, []byte{0xb8, 0x42, 0x43, 0, 0}, 1)
	private = bytes.Replace(private, []byte{0xbf, 0x77, 0, 0, 0}, []byte{0xbf, 2, 0, 0, 0}, 1)
	private = bytes.Replace(private, []byte{0x2e, 5, 0, 0}, []byte{0xb9, 4, 0, 0}, 1) // the sum
	calls := []func(*[6]uint64, int){machineCode(code), machineCode(private)}
	other := exec.Command("/proc/self/exe", "idle")
	check(other.Start())
	for start := time.Now(); time.Since(start) < time.Second; {
		for i, keep := range calls {
			got := new([6]uint64)
			keep(got, 1000)
			if want := [6]uint64{^uint64(0), ^uint64(0), ^uint64(0), ^uint64(0), 0x400921fb54442d18, 0}; *got != want {
				panic(fmt.Sprintf("registers changed in system call %d: %#x", i, *got))
			}
		}
	}
	check(other.Wait())
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "idle" {
		idleVectors()
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "breakpoint" {
		runtime.Breakpoint()
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "peer" {
		id, err := strconv.Atoi(os.Args[2])
		check(err)
		peer(id)
		return
	}
	// This call exists only in Capybara. A Linux application must always
	// go through Roomette, even if the CPU is executing it directly.
	if _, _, errno := syscall.RawSyscall(0x4342, 0, 0, 0); errno != syscall.ENOSYS {
		panic("Linux syscall escaped the guest")
	}
	mappings()
	tags()
	clocks()
	if runtime.GOARCH == "arm64" {
		counterRegisters()
	} else {
		sameCPU()
		counterInstructions()
		vectors()
		systemCalls()
	}
	processes()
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
