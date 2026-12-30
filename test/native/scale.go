//go:build ignore

// Native kernel limits and fork isolation. Run with make test-scale.
// This deliberately fills the process table inside a disposable VM.
package main

import (
	"bytes"
	"fmt"
	"runtime"
	"sync"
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

func require(ok bool, why string) {
	if !ok {
		panic(why)
	}
}

func event() (int, syscall.Errno) {
	fd, _, e := syscall.Syscall(syscall.SYS_EVENTFD2, 0, syscall.O_CLOEXEC, 0)
	return int(fd), e
}

func descriptors() {
	var lim syscall.Rlimit
	check(syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim))
	require(lim.Cur == 4096 && lim.Max == lim.Cur, "descriptor limit")
	ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	check(err)
	var files [4096]int
	n := 0
	for {
		fd, code := event()
		if code == syscall.EMFILE {
			break
		}
		require(code == 0 && fd < len(files), "eventfd")
		files[n] = fd
		n++
		check(syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: int32(fd)}))
	}
	high := files[n-1]
	require(n > 4000 && high == 4095, "last descriptor")
	require(syscall.Dup3(high, 4096, 0) == syscall.EBADF, "dup beyond limit")
	low := files[3]
	// Closing one descriptor in a child frees a number in that process.
	// The parent still holds every open description in the family.
	pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if pid == 0 {
		_, _, closed := syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(low), 0, 0)
		_, _, created := syscall.RawSyscall(syscall.SYS_EVENTFD2, 0, 0, 0)
		fd, _, dup := syscall.RawSyscall(syscall.SYS_DUP3, uintptr(high), uintptr(low), 0)
		result := uintptr(0)
		if closed != 0 || created != syscall.EMFILE || dup != 0 || fd != uintptr(low) {
			result = 51
		}
		syscall.RawSyscall(syscall.SYS_EXIT, result, 0, 0)
		for {
		}
	}
	if e != 0 {
		panic(e)
	}
	wait(int(pid))
	check(syscall.Close(low))
	// Creation of a two-ended pipe must roll back the first end when
	// there is only one slot left.
	var pair [2]int
	for range 130 {
		require(syscall.Pipe2(pair[:], 0) == syscall.EMFILE, "partial pipe creation")
	}
	fd, code := event()
	require(code == 0 && fd == low, "descriptor reuse")
	poke := func(fd int) {
		k, err := syscall.Write(fd, []byte{1, 0, 0, 0, 0, 0, 0, 0})
		check(err)
		require(k == 8, "event write")
	}
	// No watch should survive reuse. Removing the old watch moved the
	// last one to its slot, possibly across several pages of registrations.
	poke(low)
	poke(high)
	var events [3]syscall.EpollEvent
	k, err := syscall.EpollWait(ep, events[:], 0)
	check(err)
	require(k == 1 && int(events[0].Fd) == high, "moved watch or stale event")
	check(syscall.Close(ep))
	check(syscall.Close(low))
	check(syscall.Pipe2(pair[:], 0))
	require(pair[0] == ep && pair[1] == low, "pipe reuse")
	check(syscall.Close(pair[0]))
	check(syscall.Close(pair[1]))
	check(syscall.Dup3(high, low, syscall.O_CLOEXEC))
	check(syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Cur: 256, Max: lim.Max}))
	fd, code = event()
	require(code == 0 && fd == ep, "reuse below soft limit")
	_, code = event()
	require(code == syscall.EMFILE, "lowered soft limit")
	check(syscall.Close(fd))
	check(syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim))
	for _, fd := range files[:n] {
		check(syscall.Close(fd))
	}
	fmt.Println("descriptor limit and epoll reuse ok", high+1)
}

func wait(pid int) {
	var status syscall.WaitStatus
	for {
		got, err := syscall.Wait4(pid, &status, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		check(err)
		if got != pid || !status.Exited() || status.ExitStatus() != 0 {
			panic(fmt.Sprintf("child %d returned %d, status %v", pid, got, status))
		}
		return
	}
}

func free() uint64 {
	var info syscall.Sysinfo_t
	check(syscall.Sysinfo(&info))
	return info.Freeram
}

// The only surviving thread in a fork child must avoid the Go runtime.
func children(mib int) {
	var gate [2]int
	check(syscall.Pipe2(gate[:], syscall.O_CLOEXEC))
	defer syscall.Close(gate[0])
	defer syscall.Close(gate[1])
	data, err := syscall.Mmap(-1, 0, mib<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	for i := 0; i < len(data); i += 4096 {
		data[i] = byte(i/4096%251 + 1)
	}
	var pids [62]int
	before := free()
	for i := range len(pids) + 1 {
		pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if pid == 0 {
			data[0] = byte(i + 1)
			// A kernel write into the private mapping must stay in this child.
			k, _, code := syscall.RawSyscall(syscall.SYS_READ, uintptr(gate[0]), uintptr(unsafe.Pointer(&data[4096])), 1)
			var result uintptr
			if k != 1 || code != 0 || data[4096] != 87 || data[0] != byte(i+1) || data[len(data)-4096] != byte((len(data)/4096-1)%251+1) {
				result = 61
			}
			syscall.RawSyscall(syscall.SYS_EXIT, result, 0, 0)
			for {
			}
		}
		if i == len(pids) {
			require(e == syscall.EAGAIN, "expected process limit")
			break
		}
		if e != 0 {
			panic(fmt.Sprintf("fork %d: %v", i, e))
		}
		pids[i] = int(pid)
	}
	delta := before - free()
	if mib == 128 {
		require(delta < 128<<20, "fork copied the resident data")
	}
	// The parent also writes while the children retain the original mapping.
	data[len(data)-4096] = 0
	var tokens [len(pids)]byte
	for i := range tokens {
		tokens[i] = 87
	}
	k, err := syscall.Write(gate[1], tokens[:])
	check(err)
	require(k == len(tokens), "gate")
	for _, pid := range pids {
		wait(pid)
	}
	require(data[0] == 1 && data[4096] == 2, "child changed parent data")
	check(syscall.Munmap(data))
	fmt.Printf("processes %d, parent %d MiB, additional memory %d KiB\n", len(pids)+1, mib, delta>>10)
}

// Use raw syscalls only between clone and exit. Check that read-only and
// inaccessible pages remain so, then permit writes and exercise both a
// user store and a system call that fills a user buffer.
func snapshot() {
	const page = 4096
	const block = 2 << 20
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	const anon = syscall.MAP_PRIVATE | syscall.MAP_ANON
	mem, err := syscall.Mmap(-1, 0, 2*block, rw, anon)
	check(err)
	check(syscall.Madvise(mem, 14)) // MADV_HUGEPAGE
	start := uintptr(unsafe.Pointer(&mem[0]))
	aligned := (start + block - 1) &^ (uintptr(block) - 1)
	huge := mem[aligned-start : aligned-start+block]
	// One shared page is present at fork and one will be faulted in
	// by the grandchild. Neither should become a private copy.
	shared, err := syscall.Mmap(-1, 0, 2*page, rw, syscall.MAP_SHARED|syscall.MAP_ANON)
	check(err)
	shared[0] = 34
	data, err := syscall.Mmap(-1, 0, 5*page, rw, anon)
	check(err)
	addr := uintptr(unsafe.Pointer(&data[0]))
	fd, err := syscall.Open("/proc/self/exe", syscall.O_RDONLY, 0)
	check(err)
	image, err := syscall.Mmap(fd, 0, 2*page, syscall.PROT_READ, syscall.MAP_PRIVATE)
	check(err)
	check(syscall.Close(fd))
	header := uintptr(unsafe.Pointer(&image[0]))
	require(image[0] == 0x7f, "file mapping")
	check(syscall.Mprotect(image[page:], rw))
	image[page] = 55
	huge[0], huge[page], huge[block-1] = 1, 2, 3
	data[0], data[page], data[2*page], data[3*page], data[4*page] = 4, 5, 6, 7, 8
	check(syscall.Mprotect(data[:page], syscall.PROT_READ))
	check(syscall.Mprotect(data[page:2*page], syscall.PROT_NONE))
	for range 4 {
		// Fail after the page tables have been copied. The parent must
		// remain writable, and all tentative ownership must be released.
		_, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD)|syscall.CLONE_PARENT_SETTID, 0, ^uintptr(0), 0, 0, 0)
		require(e == syscall.EFAULT, "failed fork returned wrong error")
		huge[0]++
	}
	pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if pid == 0 {
		fail := uintptr(0)
		_, _, code := syscall.RawSyscall(syscall.SYS_UNAME, addr, 0, 0)
		if code != syscall.EFAULT {
			fail = 11
		}
		_, _, code = syscall.RawSyscall(syscall.SYS_UNAME, addr+page, 0, 0)
		if code != syscall.EFAULT {
			fail = 12
		}
		_, _, code = syscall.RawSyscall(syscall.SYS_MPROTECT, addr, page*2, rw)
		if code != 0 || data[0] != 4 || data[page] != 5 {
			fail = 13
		}
		_, _, code = syscall.RawSyscall(syscall.SYS_UNAME, addr, 0, 0)
		if code != 0 || data[0] != 'C' {
			fail = 14
		}
		data[page] = 29
		// The first file page is borrowed, the second already private.
		_, _, code = syscall.RawSyscall(syscall.SYS_MPROTECT, header, page, rw)
		if code != 0 || image[0] != 0x7f || image[page] != 55 {
			fail = 22
		} else {
			image[0], image[page] = 41, 42
		}
		// Discard and unmap only in the child. A whole huge mapping
		// remains intact in the parent while this one is split.
		huge[0] = 77
		_, _, code = syscall.RawSyscall(syscall.SYS_MADVISE, aligned+page, page, syscall.MADV_DONTNEED)
		if code != 0 || huge[page] != 0 || huge[block-1] != 3 {
			fail = 15
		}
		_, _, code = syscall.RawSyscall(syscall.SYS_MUNMAP, aligned+2*page, page, 0)
		if code != 0 {
			fail = 16
		}
		// A mapped neighbor forces a move. The new address must
		// still refer to the correct private frame.
		moved, _, code := syscall.RawSyscall6(syscall.SYS_MREMAP, addr+3*page, page, 2*page, 1, 0, 0)
		if code != 0 || moved == addr+3*page {
			fail = 17
		} else {
			_, _, code = syscall.RawSyscall(syscall.SYS_UNAME, moved, 0, 0)
			if code != 0 {
				fail = 18
			}
		}
		grand, _, code := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if grand == 0 {
			if data[page] != 29 || data[2*page] != 6 || huge[0] != 77 {
				syscall.RawSyscall(syscall.SYS_EXIT, 21, 0, 0)
			}
			if shared[0] != 34 || shared[page] != 0 {
				syscall.RawSyscall(syscall.SYS_EXIT, 22, 0, 0)
			}
			shared[0], shared[page] = 35, 36
			data[page], data[2*page], huge[block-1] = 71, 72, 73
			syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
			for {
			}
		}
		if code != 0 {
			fail = 19
		} else {
			var status uint32
			n, _, waitCode := syscall.RawSyscall6(syscall.SYS_WAIT4, grand, uintptr(unsafe.Pointer(&status)), 0, 0, 0, 0)
			if waitCode != 0 || n != grand || status != 0 || data[page] != 29 || data[2*page] != 6 || huge[block-1] != 3 {
				fail = 20
			}
		}
		syscall.RawSyscall(syscall.SYS_EXIT, fail, 0, 0)
		for {
		}
	}
	if e != 0 {
		panic(e)
	}
	wait(int(pid))
	check(syscall.Mprotect(data, rw))
	require(data[0] == 4 && data[page] == 5 && data[2*page] == 6 && data[3*page] == 7 && data[4*page] == 8, "private mapping changed in child")
	require(huge[0] == 5 && huge[page] == 2 && huge[block-1] == 3, "huge mapping changed in child")
	require(image[0] == 0x7f && image[page] == 55, "file page changed in child")
	require(shared[0] == 35 && shared[page] == 36, "shared mapping lost across fork")
	check(syscall.Munmap(shared))
	check(syscall.Munmap(image))
	huge[page]++
	data[page]++
	check(syscall.Munmap(mem))
	check(syscall.Munmap(data))
	fmt.Println("fork isolation ok")
}

func pipeIO(fd int, b []byte, write bool) {
	for {
		var n int
		var err error
		if write {
			n, err = syscall.Write(fd, b)
		} else {
			n, err = syscall.Read(fd, b)
		}
		if err != syscall.EINTR {
			check(err)
			require(n == len(b), "short transfer")
			return
		}
	}
}

// Each write is atomic but frequently wraps around the end of a page.
// Verify records from competing writers while the reader can block.
func sharedPipe() {
	const writers, rounds = 4, 1500
	var fd [2]int
	check(syscall.Pipe2(fd[:], syscall.O_CLOEXEC))
	defer syscall.Close(fd[0])
	defer syscall.Close(fd[1])
	var done sync.WaitGroup
	done.Add(writers)
	for id := range writers {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer done.Done()
			var b [373]byte
			for j := range rounds {
				b[0], b[1], b[2] = byte(id), byte(j), byte(j>>8)
				for k := 3; k < len(b); k++ {
					b[k] = byte(k + id*17 + j)
				}
				pipeIO(fd[1], b[:], true)
			}
		}()
	}
	var want [writers]int
	for range writers * rounds {
		var b [373]byte
		pipeIO(fd[0], b[:], false)
		id, j := int(b[0]), int(b[1])|int(b[2])<<8
		require(id < writers && j == want[id] && j < rounds, "out of order")
		for k := 3; k < len(b); k++ {
			require(b[k] == byte(k+id*17+j), "mixed writes")
		}
		want[id]++
	}
	done.Wait()
	fmt.Println("atomic pipe writes ok")
}

// A fork changes page permissions on all CPUs. Use a buffer that crosses
// a page boundary while other threads fork, duplicate and close files.
func forkDuringIO() {
	workers := max(1, runtime.NumCPU()-1)
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	const anon = syscall.MAP_ANON | syscall.MAP_PRIVATE
	data, err := syscall.Mmap(-1, 0, 4096, rw, anon)
	check(err)
	var started, done sync.WaitGroup
	var stop atomic.Bool
	started.Add(workers)
	done.Add(workers)
	for i := range workers {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			defer done.Done()
			var fd [2]int
			check(syscall.Pipe2(fd[:], syscall.O_CLOEXEC))
			defer syscall.Close(fd[0])
			defer syscall.Close(fd[1])
			buf, err := syscall.Mmap(-1, 0, 34*4096, rw, anon)
			check(err)
			dst, fresh := buf[4001:5025], buf[8192:]
			var src [1024]byte
			pid, tid := syscall.Getpid(), syscall.Gettid()
			var prev syscall.Timespec
			for j := 0; j < 1500 || !stop.Load(); j++ {
				// Race faults in a private mapping with snapshots and COW.
				if j%64 == 0 {
					check(syscall.Madvise(fresh, syscall.MADV_DONTNEED))
					for k := 0; k < len(fresh); k += 4096 {
						require(fresh[k] == 0, "dirty page during fork")
						fresh[k] = byte(i + 1)
					}
				}
				require(fresh[(j%32)*4096] == byte(i+1), "lost page during fork")
				src[j%len(src)] = byte(i + j)
				pipeIO(fd[1], src[:], true)
				pipeIO(fd[0], dst, false)
				require(bytes.Equal(src[:], dst), "pipe crossed a remapped page")
				require(syscall.Getpid() == pid && syscall.Gettid() == tid, "unstable identity")
				var ts syscall.Timespec
				_, _, e := syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&ts)), 0)
				require(e == 0 && (ts.Sec > prev.Sec || ts.Sec == prev.Sec && ts.Nsec >= prev.Nsec), "clock went backwards")
				prev = ts
				flag, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd[0]), syscall.F_GETFD, 0)
				require(e == 0 && flag == syscall.FD_CLOEXEC, "descriptor flags")
				want := uintptr(j & 1)
				_, _, e = syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd[1]), syscall.F_SETFD, want)
				require(e == 0, "set descriptor flags")
				flag, _, e = syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd[1]), syscall.F_GETFD, 0)
				require(e == 0 && flag == want, "concurrent descriptor flags")
				if j == 0 {
					started.Done()
				}
			}
			check(syscall.Munmap(buf))
		}()
	}
	started.Wait()
	for i := range 24 {
		data[0] = byte(i)
		pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if pid == 0 {
			if data[0] != byte(i) {
				syscall.RawSyscall(syscall.SYS_EXIT, 31, 0, 0)
			}
			data[0] = 251
			syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
			for {
			}
		}
		if e != 0 {
			panic(e)
		}
		data[0] = byte(i + 1)
		wait(int(pid))
		require(data[0] == byte(i+1), "child write visible after concurrent fork")
		check(syscall.Dup3(1, 3000, syscall.O_CLOEXEC))
		check(syscall.Close(3000))
	}
	stop.Store(true)
	done.Wait()
	check(syscall.Munmap(data))
	fmt.Println("concurrent fork and pipe I/O ok")
}

// A change can start or end within a leaf table, span complete ones
// or split a huge mapping. Check both edges and the pages just outside.
func leafRanges() {
	const page, block = 4096, 2 << 20
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	for _, huge := range []bool{false, true} {
		mem, err := syscall.Mmap(-1, 0, 6*block, rw, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		check(err)
		if huge {
			check(syscall.Madvise(mem, 14))
		} // MADV_HUGEPAGE
		skip := -uintptr(unsafe.Pointer(&mem[0])) & (block - 1)
		data := mem[skip : skip+5*block]
		for _, span := range [][2]int{{page, 3 * page}, {block, 2 * block}, {block - page, block + page}, {2*block - page, 4*block + page}} {
			start, end := span[0], span[1]
			for i := start - page; i <= end; i += page {
				data[i] = 91
			}
			check(syscall.Mprotect(data[start:end], syscall.PROT_READ))
			for _, i := range []int{start, end - page} {
				_, _, e := syscall.RawSyscall(syscall.SYS_UNAME, uintptr(unsafe.Pointer(&data[i])), 0, 0)
				require(e == syscall.EFAULT && data[i] == 91, "writable protected page")
			}
			data[start-page]++
			data[end]++
			check(syscall.Mprotect(data[start:end], rw))
			check(syscall.Madvise(data[start:end], syscall.MADV_DONTNEED))
			require(data[start-page] == 92 && data[end] == 92, "discard crossed a mapping boundary")
			for i := start; i < end; i += page {
				require(data[i] == 0, "page retained after discard")
				data[i] = 1
			}
		}
		check(syscall.Munmap(mem))
	}
	fmt.Println("page-table boundaries ok")
}

// With a 576 MiB family allowance, 60K sparse pages and their leaf
// tables occupy about 480 MiB. A clone runs out of room part way through
// its 240 MiB of page tables while the parent still has space to run.
func pressure() {
	const stride = 2 << 20
	const size = 120 << 30
	data, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	for i := 0; i < len(data); i += stride {
		data[i] = byte(i/stride%251 + 1)
	}
	before := free()
	for j := range 2 {
		pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
		if pid == 0 {
			syscall.RawSyscall(syscall.SYS_EXIT, 61, 0, 0)
			for {
			}
		}
		require(e == syscall.ENOMEM, "expected a partial fork to run out of memory")
		for i := 0; i < len(data); i += stride {
			require(data[i] == byte(i/stride%251+1+j), "page lost after failed fork")
			data[i]++
		}
	}
	require(free()+(1<<20) >= before, "failed fork retained page tables")
	check(syscall.Munmap(data))
	// With the data released, there is room for the tables again.
	pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if pid == 0 {
		syscall.RawSyscall(syscall.SYS_EXIT, 0, 0, 0)
		for {
		}
	}
	if e != 0 {
		panic(e)
	}
	wait(int(pid))
	fmt.Println("partial fork rollback ok")
}

// Vary both alignments and both sides of the copy loop's boundary.
// Place the final byte next to a protected page and change the ring
// position on each transfer. Check the destination's edges too.
func pipeBounds() {
	const page = 4096
	buf, err := syscall.Mmap(-1, 0, 6*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	check(err)
	check(syscall.Mprotect(buf[2*page:3*page], syscall.PROT_NONE))
	check(syscall.Mprotect(buf[5*page:], syscall.PROT_NONE))
	var pair [2]int
	check(syscall.Pipe2(pair[:], syscall.O_CLOEXEC))
	src, dst := buf[:2*page], buf[3*page:5*page]
	for i := range src {
		src[i] = byte(i*17 + i/127)
	}
	for _, n := range []int{1, 15, 16, 17, 31, 32, 33, 63, 64, 65, 127, 191, 373, 1023, 1024, 4095, 4096} {
		for i := range 16 {
			a, b := len(src)-n-i, len(dst)-n-(5*i)%16
			dst[b-1] = 97
			if b+n < len(dst) {
				dst[b+n] = 98
			}
			clear(dst[b : b+n])
			pipeIO(pair[1], src[a:a+n], true)
			pipeIO(pair[0], dst[b:b+n], false)
			require(bytes.Equal(src[a:a+n], dst[b:b+n]), "unaligned pipe data")
			require(dst[b-1] == 97 && (b+n == len(dst) || dst[b+n] == 98), "overwrote destination")
		}
	}
	check(syscall.Close(pair[0]))
	check(syscall.Close(pair[1]))
	check(syscall.Munmap(buf))
	fmt.Println("pipe buffer boundaries ok")
}

// The shadow MMU gives each process a bank of 16 address space IDs.
// A native process slot is cheaper. Keep all banks live, check a refusal,
// then repeat after exit to verify that every bank can be reused.
func shadowSlots() {
	const shadow, probe, open = 0x4342, 0, 1
	_, _, e := syscall.RawSyscall(shadow, probe, 0, 0)
	if e == syscall.ENOSYS {
		return
	}
	require(e == 0, "shadow probe")
	var gate, ready [2]int
	for _, pair := range []*[2]int{&gate, &ready} {
		check(syscall.Pipe2(pair[:], syscall.O_CLOEXEC))
		defer syscall.Close(pair[0])
		defer syscall.Close(pair[1])
	}
	mem, err := syscall.Mmap(-1, 0, 1<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(mem)
	addr := uintptr(unsafe.Pointer(&mem[0]))
	var pids [13]int
	for range 2 {
		for i := range pids {
			pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
			if pid == 0 {
				_, _, code := syscall.RawSyscall(shadow, open, addr, uintptr(len(mem)))
				mem[0] = byte(code)
				n, _, err := syscall.RawSyscall(syscall.SYS_WRITE, uintptr(ready[1]), addr, 1)
				if n == 1 && err == 0 {
					n, _, err = syscall.RawSyscall(syscall.SYS_READ, uintptr(gate[0]), addr, 1)
				}
				var result uintptr
				if n != 1 || err != 0 {
					result = 71
				}
				syscall.RawSyscall(syscall.SYS_EXIT, result, 0, 0)
				for {
				}
			}
			if e != 0 {
				panic(e)
			}
			pids[i] = int(pid)
			pipeIO(ready[0], mem[:1], false)
			want := byte(0)
			if i == len(pids)-1 {
				want = byte(syscall.ENOMEM)
			}
			require(mem[0] == want, "shadow MMU limit")
		}
		pipeIO(gate[1], mem[:len(pids)], true)
		for _, pid := range pids {
			wait(pid)
		}
	}
	fmt.Println("shadow MMU limit and reuse ok")
}

// Status flags belong to the open description. Readers through a
// duplicate must see a complete update, even during parallel pipe I/O.
// A child shares this state but has its own close-on-exec bits.
func sharedStatus() {
	var fd [2]int
	check(syscall.Pipe2(fd[:], syscall.O_CLOEXEC))
	defer syscall.Close(fd[0])
	defer syscall.Close(fd[1])
	alias, err := syscall.Dup(fd[1])
	check(err)
	defer syscall.Close(alias)
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	for _, writer := range []int{fd[1], alias} {
		ready.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ready.Done()
			<-start
			for i := range 8000 {
				x := uintptr(syscall.O_NONBLOCK)
				if i&1 == 0 {
					x = syscall.O_APPEND
				}
				_, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(writer), syscall.F_SETFL, x)
				require(e == 0, "set shared status")
				v, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(alias), syscall.F_GETFL, 0)
				require(e == 0 && (v == syscall.O_WRONLY|syscall.O_NONBLOCK || v == syscall.O_WRONLY|syscall.O_APPEND), "torn status flags")
			}
		}()
	}
	ready.Wait()
	close(start)
	var src, dst [64]byte
	for i := range 4000 {
		src[i%len(src)] = byte(i)
		pipeIO(fd[1], src[:], true)
		pipeIO(fd[0], dst[:], false)
		require(src == dst, "transfer during status change")
	}
	done.Wait()
	pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if pid == 0 {
		_, _, err := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(alias), syscall.F_SETFL, syscall.O_NONBLOCK|syscall.O_APPEND)
		syscall.RawSyscall(syscall.SYS_EXIT, uintptr(err), 0, 0)
		for {
		}
	}
	if e != 0 {
		panic(e)
	}
	wait(int(pid))
	v, _, e := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd[1]), syscall.F_GETFL, 0)
	require(e == 0 && v == syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_APPEND, "inherited status")
	for i, n := range []int{alias, fd[1]} {
		v, _, e = syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(n), syscall.F_GETFD, 0)
		require(e == 0 && v == uintptr(i)*syscall.FD_CLOEXEC, "descriptor flags changed with status")
	}
	fmt.Println("shared status flags ok")
}

// The process starts with mask zero and each worker holds a different
// mask. A correct exchange only permutes these values. A lost update
// leaves a duplicate even if every return value is in range.
func sharedUmask() {
	const workers = 8
	previous := syscall.Umask(0)
	defer syscall.Umask(previous)

	start := make(chan struct{})
	var ready, done sync.WaitGroup
	var held [workers]uintptr
	ready.Add(workers)
	done.Add(workers)
	for i := range workers {
		go func() {
			defer done.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			mask := uintptr(i + 1)
			ready.Done()
			<-start
			for range 4096 {
				old, _, err := syscall.RawSyscall(syscall.SYS_UMASK, 07000|mask, 0, 0)
				require(err == 0 && old <= workers, "invalid umask")
				mask = old
			}
			held[i] = mask
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	last := syscall.Umask(07777)
	require(last >= 0 && last <= workers, "final umask")
	seen := 1 << last
	for _, mask := range held {
		seen |= 1 << mask
	}
	require(seen == 1<<(workers+1)-1, "lost umask exchange")
	require(syscall.Umask(0027) == 0777, "umask permission bits")

	pid, _, e := syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
	if pid == 0 {
		old, _, err := syscall.RawSyscall(syscall.SYS_UMASK, 0077, 0, 0)
		var result uintptr
		if err != 0 || old != 0027 {
			result = 73
		}
		syscall.RawSyscall(syscall.SYS_EXIT, result, 0, 0)
		for {
		}
	}
	if e != 0 {
		panic(e)
	}
	wait(int(pid))
	const name = "/tmp/umask-test"
	fd, err := syscall.Open(name, syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY, 0666)
	check(err)
	var st syscall.Stat_t
	check(syscall.Fstat(fd, &st))
	check(syscall.Close(fd))
	check(syscall.Unlink(name))
	require(st.Mode&0777 == 0640, "child changed parent's umask")
	check(syscall.Mkdir(name, 0777))
	check(syscall.Stat(name, &st))
	check(syscall.Rmdir(name))
	require(st.Mode&0777 == 0750, "directory umask")
	fd, err = syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	check(err)
	check(syscall.Bind(fd, &syscall.SockaddrUnix{Name: name}))
	check(syscall.Stat(name, &st))
	check(syscall.Close(fd))
	check(syscall.Unlink(name))
	require(st.Mode&0777 == 0750, "socket umask")
	fmt.Println("shared umask exchange and inheritance ok")
}

// Each worker writes its own byte of the same fresh page. No store can
// disappear when two CPUs try to install different frames in one slot.
func faultRaces() {
	const workers = 8
	const page = 4096
	const count = 4096
	data, err := syscall.Mmap(-1, 0, count*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(data)
	vec := make([]byte, count)
	checkResidency := func(stride int) {
		_, _, e := syscall.RawSyscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&vec[0])))
		if e != 0 {
			panic(e)
		}
		for i, v := range vec {
			require((v&1 != 0) == (stride > 0 && i%stride == 0), "unexpected resident page")
		}
	}
	for _, stride := range []int{1, 17, 1, 3} {
		check(syscall.Madvise(data, syscall.MADV_DONTNEED))
		checkResidency(0)
		var ready, done sync.WaitGroup
		start := make(chan struct{})
		ready.Add(workers)
		done.Add(workers)
		for w := range workers {
			go func() {
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				ready.Done()
				<-start
				for i := 0; i < count; i += stride {
					offset := i*page + w*128
					require(data[offset] == 0, "dirty fresh page")
					data[offset] = byte(1 + (i+w)%251)
				}
				done.Done()
			}()
		}
		ready.Wait()
		close(start)
		done.Wait()
		checkResidency(stride)
		for i := 0; i < count; i += stride {
			for w := range workers {
				require(data[i*page+w*128] == byte(1+(i+w)%251), "lost first write")
			}
		}
	}
	fmt.Println("racing faults and sparse residency ok")
}

// A short query may write across a page boundary. A missing or
// protected result page must still take the ordinary fault path.
func shortResidency() {
	const page = 4096
	const rw = syscall.PROT_READ | syscall.PROT_WRITE
	b, err := syscall.Mmap(-1, 0, 36*page, rw, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(b)
	base := uintptr(unsafe.Pointer(&b[0]))
	out := base + 35*page - 16
	for i := 0; i < 33; i += 2 {
		b[i*page] = 1
	}
	for _, n := range []int{32, 31, 32, 33, 32} {
		_, _, e := syscall.RawSyscall(syscall.SYS_MINCORE, base, uintptr(n*page-1), out)
		require(e == 0, "split residency vector")
		for i := range n {
			require(b[35*page-16+i]&1 == byte(1-i%2), "incorrect residency")
		}
	}
	check(syscall.Mprotect(b[35*page:], syscall.PROT_READ))
	_, _, e := syscall.RawSyscall(syscall.SYS_MINCORE, base, 32*page, out)
	require(e == syscall.EFAULT, "mincore wrote through read-only page")
	_, _, e = syscall.RawSyscall(syscall.SYS_MINCORE, base+1, page, out)
	require(e == syscall.EINVAL, "unaligned mincore")
}

// A private wake can go directly to the selected thread. Park on
// staging words first so that the checks never depend on a sleep or
// on which CPU entered the kernel first. The two destinations have
// the same short lookup tag. Only the full key may choose a waiter.
func wakePairs() {
	const wait, wake, move = 128, 129, 132
	const rounds = 64
	b, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(b)
	base := uintptr(unsafe.Pointer(&b[0]))
	done := make(chan int, 2)
	for i := range 2 {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			timeout := syscall.Timespec{Sec: 10}
			for n := 0; n < rounds; {
				_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, base+16+uintptr(i)*8, wait, 0, uintptr(unsafe.Pointer(&timeout)), 0, 0)
				if e == syscall.EINTR {
					continue
				}
				require(e == 0, "private wait")
				done <- i
				n++
			}
		}()
	}
	until := time.Now().Add(15 * time.Second)
	park := func(i int) {
		from, to := base+16+uintptr(i)*8, base+uintptr(i)*4
		for {
			n, _, e := syscall.Syscall6(syscall.SYS_FUTEX, from, move, 0, 1, to, 0)
			require(e == 0 && n <= 1 && time.Now().Before(until), "private wait did not park")
			if n == 1 {
				break
			}
			runtime.Gosched()
		}
	}
	for round := range rounds {
		park(0)
		park(1)
		for j := range 2 {
			i := (round + j) & 1
			to := base + uintptr(i)*4
			for {
				n, _, e := syscall.RawSyscall(syscall.SYS_FUTEX, to, wake, 1)
				require(e == 0 && n <= 1, "private wake")
				if n == 1 {
					break
				}
				// A signal may interrupt the requeued wait. The
				// worker retries on its original staging word.
				park(i)
			}
			require(<-done == i, "woke a waiter on another word")
			n, _, e := syscall.RawSyscall(syscall.SYS_FUTEX, to, wake, 1)
			require(e == 0 && n == 0, "duplicate private wake")
		}
	}
	fmt.Println("private futex pairs ok")
}

// Keep a pair of pinned threads exchanging a private futex until a
// third runnable thread has taken several turns. Each side checks the
// deadline so starvation also fails on a single CPU.
func futexProgress() {
	prior := runtime.GOMAXPROCS(3)
	defer runtime.GOMAXPROCS(prior)
	var turn, stop uint32
	word := uintptr(unsafe.Pointer(&turn))
	until := time.Now().Add(15 * time.Second)
	done := make(chan bool, 2)
	for side := range uint32(2) {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			timeout := syscall.Timespec{Sec: 10}
			for {
				n := atomic.LoadUint32(&turn)
				if n == ^uint32(0) {
					break
				}
				if n&1 != side {
					_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, word, 128, uintptr(n), uintptr(unsafe.Pointer(&timeout)), 0, 0)
					require(e == 0 || e == syscall.EAGAIN || e == syscall.EINTR, "peer stalled")
					continue
				}
				if n&255 == 0 {
					require(time.Now().Before(until), "observer starved")
				}
				next := n + 1
				if atomic.LoadUint32(&stop) != 0 {
					next = ^uint32(0)
				}
				atomic.StoreUint32(&turn, next)
				woken, _, e := syscall.RawSyscall(syscall.SYS_FUTEX, word, 129, 1)
				require(e == 0 && woken <= 1, "peer wake")
			}
			done <- true
		}()
	}
	for range 16 {
		start := atomic.LoadUint32(&turn)
		for atomic.LoadUint32(&turn)-start < 64 {
			require(time.Now().Before(until), "peer starved")
			syscall.RawSyscall(syscall.SYS_SCHED_YIELD, 0, 0, 0)
		}
	}
	atomic.StoreUint32(&stop, 1)
	<-done
	<-done
	fmt.Println("private futex progress ok")
}

// Move waiters onto a staging word one at a time. This avoids guessing
// when any particular worker has actually entered the kernel.
func requeue() {
	const private = 128
	const wake = 1
	const move = 3
	const compare = 4
	const workers = 4
	b, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	defer syscall.Munmap(b)
	from := uintptr(unsafe.Pointer(&b[0]))
	ready, to := from+4, from+8
	done := make(chan syscall.Errno, workers)
	for range workers {
		go func() {
			timeout := syscall.NsecToTimespec(time.Now().Add(10 * time.Second).UnixNano())
			const waitBitsetRealtime = 9 | 256
			_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, from, private|waitBitsetRealtime, 0, uintptr(unsafe.Pointer(&timeout)), 0, 2)
			done <- e
		}()
	}
	until := time.Now().Add(8 * time.Second)
	for count := uintptr(0); count < workers; {
		n, _, e := syscall.Syscall6(syscall.SYS_FUTEX, from, private|move, 0, 1, ready, 0)
		require(e == 0 && n <= 1 && time.Now().Before(until), "futex requeue failed")
		count += n
		if n == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, ready, private|compare, 1, 2, to, 1)
	require(e == syscall.EAGAIN, "futex requeued despite wrong value")
	_, _, e = syscall.Syscall6(syscall.SYS_FUTEX, ready, private|move, 0, 1, to+1, 0)
	require(e == syscall.EINVAL, "unaligned futex target")
	_, _, e = syscall.Syscall6(syscall.SYS_FUTEX, ready, private|move, 0, 1, 0, 0)
	require(e == syscall.EFAULT, "unmapped futex target")
	_, _, e = syscall.Syscall6(syscall.SYS_FUTEX, ready, private|move, 0, ^uintptr(0), to, 0)
	require(e == syscall.EINVAL, "negative futex move count")
	n, _, e := syscall.Syscall6(syscall.SYS_FUTEX, ready, private|compare, 1, 2, to, 0)
	require(e == 0 && n == 3, "wrong number woken or moved")
	const wakeBitset = 10
	n, _, e = syscall.Syscall6(syscall.SYS_FUTEX, to, private|wakeBitset, workers, 0, 0, 1)
	require(e == 0 && n == 0, "lost requeued wait mask")
	for i, addr := range []uintptr{from, ready, to} {
		n, _, e = syscall.Syscall6(syscall.SYS_FUTEX, addr, private|wake, workers, 0, 0, 0)
		require(e == 0 && n == uintptr(i), "waiter on wrong word")
	}
	for range workers {
		require(<-done == 0, "requeued waiter failed")
	}
	// Keep the timeout when the waiter changes word. Nobody wakes it.
	go func() {
		timeout := syscall.Timespec{Nsec: 250000000}
		_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, from, private, 0, uintptr(unsafe.Pointer(&timeout)), 0, 0)
		done <- e
	}()
	for {
		n, _, e := syscall.Syscall6(syscall.SYS_FUTEX, from, private|compare, 0, 1, to, 0)
		require(e == 0 && n <= 1 && time.Now().Before(until), "timed futex requeue")
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case e := <-done:
		require(e == syscall.ETIMEDOUT, "requeue changed timeout result")
	case <-time.After(3 * time.Second):
		panic("requeue lost timeout")
	}
	n, _, e = syscall.Syscall6(syscall.SYS_FUTEX, to, private|wake, 1, 0, 0, 0)
	require(e == 0 && n == 0, "expired waiter still on queue")
	fmt.Println("futex requeue ok")
}

// Hold the connections open across short reads, nonblocking retries,
// epoll changes, wraparound and a shutdown. Concurrent writers share
// their endpoint through dup, so their transfers must use the same lock.
func localStream() {
	ln, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	check(err)
	defer syscall.Close(ln)
	check(syscall.Bind(ln, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))
	check(syscall.Listen(ln, 1))
	addr, err := syscall.Getsockname(ln)
	check(err)
	tx, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	check(err)
	defer syscall.Close(tx)
	check(syscall.Connect(tx, addr))
	rx, _, err := syscall.Accept(ln)
	check(err)
	defer syscall.Close(rx)
	check(syscall.SetNonblock(tx, true))
	check(syscall.SetNonblock(rx, true))

	ep, err := syscall.EpollCreate1(0)
	check(err)
	defer syscall.Close(ep)
	watch := func(set, fd int) {
		ev := syscall.EpollEvent{Events: 1<<31 | syscall.EPOLLIN, Fd: int32(fd)}
		check(syscall.EpollCtl(set, syscall.EPOLL_CTL_ADD, fd, &ev))
	}
	edges := func(set, want int) {
		var events [3]syscall.EpollEvent
		n, err := syscall.EpollWait(set, events[:], 0)
		check(err)
		require(n == want, "lost or repeated loopback edge")
	}
	watch(ep, rx)
	copyOne := func() {
		n, err := syscall.Write(tx, []byte{9, 11})
		check(err)
		require(n == 2, "short local write")
		edges(ep, 1)
		var b [1]byte
		for _, want := range []byte{9, 11} {
			n, err := syscall.Read(rx, b[:])
			check(err)
			require(n == 1 && b[0] == want, "local read")
			edges(ep, 0)
		}
	}
	for range 8 {
		copyOne()
	}
	alias, err := syscall.Dup(rx)
	check(err)
	other, err := syscall.EpollCreate1(0)
	check(err)
	watch(ep, alias)
	watch(other, rx)
	_, err = syscall.Write(tx, []byte{19})
	check(err)
	edges(ep, 2)
	edges(other, 1)
	check(syscall.EpollCtl(ep, syscall.EPOLL_CTL_DEL, alias, nil))
	check(syscall.Close(alias))
	check(syscall.Close(other))
	// A stale watch hint must not dereference the freed epoll page.
	var b [1]byte
	n, err := syscall.Read(rx, b[:])
	check(err)
	require(n == 1 && b[0] == 19, "read after removing duplicate")
	copyOne()

	second, err := syscall.Dup(tx)
	check(err)
	defer syscall.Close(second)
	const bytesPerWriter = 256 << 10
	var writers sync.WaitGroup
	for i, fd := range []int{tx, second} {
		writers.Add(1)
		go func() {
			defer writers.Done()
			block := bytes.Repeat([]byte{byte(i + 1)}, 4093)
			for left := bytesPerWriter; left > 0; {
				n, err := syscall.Write(fd, block[:min(left, len(block))])
				if err == syscall.EAGAIN {
					runtime.Gosched()
					continue
				}
				check(err)
				require(n > 0, "no local write progress")
				left -= n
			}
		}()
	}
	var totals [3]int
	var buf [1531]byte
	for totals[1]+totals[2] < 2*bytesPerWriter {
		n, err := syscall.Read(rx, buf[:])
		if err == syscall.EAGAIN {
			runtime.Gosched()
			continue
		}
		check(err)
		require(n > 0, "premature loopback EOF")
		for _, v := range buf[:n] {
			require(v == 1 || v == 2, "unexpected local data")
			totals[v]++
		}
	}
	writers.Wait()
	require(totals[1] == bytesPerWriter && totals[2] == bytesPerWriter, "lost concurrent writes")
	_, err = syscall.Read(rx, b[:])
	require(err == syscall.EAGAIN, "empty stream was ready")
	check(syscall.Shutdown(second, syscall.SHUT_WR))
	edges(ep, 1)
	n, err = syscall.Read(rx, b[:])
	check(err)
	require(n == 0, "missing loopback EOF")
	fmt.Println("local stream and epoll edges ok")
}

// Add an observer to a pipe already in active use. Each drain must
// clear the previous edge, even if the same CPU refills the pipe.
func pipeObserver() {
	var fds [2]int
	check(syscall.Pipe2(fds[:], syscall.O_NONBLOCK))
	r, w := fds[0], fds[1]
	defer syscall.Close(r)
	defer syscall.Close(w)
	ep, err := syscall.EpollCreate1(0)
	check(err)
	defer syscall.Close(ep)
	buf := []byte{17}
	for range 16 {
		pipeIO(w, buf, true)
		pipeIO(r, buf, false)
	}
	check(syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, r, &syscall.EpollEvent{Events: syscall.EPOLLIN | 1<<31, Fd: 73}))
	var events [1]syscall.EpollEvent
	for range 16 {
		pipeIO(w, buf, true)
		n, err := syscall.EpollWait(ep, events[:], 0)
		check(err)
		require(n == 1 && events[0].Fd == 73, "lost edge on active pipe")
		n, err = syscall.EpollWait(ep, events[:], 0)
		check(err)
		require(n == 0, "duplicate edge on active pipe")
		// Exercise a shared descriptor lookup before draining the pipe.
		// The level drops and rises again between two epoll calls.
		_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(r), syscall.F_GETFL, 0)
		require(errno == 0, "pipe status")
		pipeIO(r, buf, false)
	}
	fmt.Println("active pipe observer ok")
}

func main() {
	runtime.LockOSThread()
	fmt.Println("active CPUs", runtime.NumCPU())
	descriptors()
	snapshot()
	children(1)
	children(128)
	shadowSlots()
	snapshot()
	pipeBounds()
	pipeObserver()
	sharedPipe()
	sharedStatus()
	forkDuringIO()
	leafRanges()
	faultRaces()
	shortResidency()
	requeue()
	wakePairs()
	futexProgress()
	localStream()
	pressure()
	sharedUmask()
	fmt.Println("scaling checks passed")
}
