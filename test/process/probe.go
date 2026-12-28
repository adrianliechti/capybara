//go:build ignore

// A user program that misuses the kernel on request. It takes the place of
// Roomette in the process tests and reads commands from its console.
package main

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

func call(n, a, b, c, d, e, f uintptr) syscall.Errno {
	_, _, errno := syscall.RawSyscall6(n, a, b, c, d, e, f)
	return errno
}

// Pointers that no system call may follow.
func hostile() error {
	if err := bases(); err != nil {
		return err
	}
	page, err := syscall.Mmap(-1, 0, 2*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return err
	}
	if err := syscall.Mprotect(page[4096:], syscall.PROT_NONE); err != nil {
		return err
	}
	edge := uintptr(unsafe.Pointer(&page[4096])) - 4
	pointers := badPointers(edge)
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
	for _, op := range []uintptr{0, 1, 2, 3, 4, 5, 6, 7, 10} { // SSH-only control operations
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

func badPointers(edge uintptr) []uintptr {
	return []uintptr{
		0, 1, 4096,
		0x40080000, 0x40700000, 0x41fff000, 0x7ffff000, // kernel RAM, identity
		0xffff000000000000, 0xffff000040080000, // ARM64 direct map
		0xffff800000000000, 0xffff800040080000, // AMD64 direct map
		0x7ffffffff000, 0x800000000000, 0xfffffffffffff000, ^uintptr(0),
		edge, // crosses into an inaccessible page
	}
}

func openVolume(name string) (uintptr, syscall.Errno) {
	path, _ := syscall.BytePtrFromString("/dev/volume/" + name)
	fd, _, errno := syscall.RawSyscall6(syscall.SYS_OPENAT, ^uintptr(99), uintptr(unsafe.Pointer(path)), syscall.O_RDWR, 0, 0, 0)
	return fd, errno
}

// hostileDisk misuses the calls for a volume and then uses it properly.
func hostileDisk(name, foreign string) error {
	fd, errno := openVolume(name)
	if errno != 0 {
		return fmt.Errorf("open: %v", errno)
	}
	if _, errno := openVolume(foreign); errno != syscall.EACCES {
		return fmt.Errorf("open of a foreign volume: %v", errno)
	}
	if _, errno := openVolume(name); errno != syscall.EBUSY {
		return fmt.Errorf("second open: %v", errno)
	}
	page, err := syscall.Mmap(-1, 0, 2*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return err
	}
	if err := syscall.Mprotect(page[4096:], syscall.PROT_NONE); err != nil {
		return err
	}
	good := uintptr(unsafe.Pointer(&page[0]))
	for i := range page[:4096] {
		page[i] = byte(i * 7)
	}
	if errno := call(syscall.SYS_PWRITE64, fd, good, 4096, 1<<20, 0, 0); errno != 0 {
		return fmt.Errorf("write: %v", errno)
	}
	for _, p := range badPointers(good + 4092) {
		vector := [2]uintptr{p, 4096}
		v := uintptr(unsafe.Pointer(&vector))
		for what, errno := range map[string]syscall.Errno{
			"pread":          call(syscall.SYS_PREAD64, fd, p, 4096, 1<<20, 0, 0),
			"pwrite":         call(syscall.SYS_PWRITE64, fd, p, 4096, 1<<20, 0, 0),
			"preadv":         call(syscall.SYS_PREADV, fd, p, 1, 1<<20, 0, 0),
			"pwritev":        call(syscall.SYS_PWRITEV, fd, p, 1, 1<<20, 0, 0),
			"preadv buffer":  call(syscall.SYS_PREADV, fd, v, 1, 1<<20, 0, 0),
			"pwritev buffer": call(syscall.SYS_PWRITEV, fd, v, 1, 1<<20, 0, 0),
		} {
			if errno == 0 {
				return fmt.Errorf("%s accepted %#x", what, p)
			}
		}
	}
	const punch = 3
	huge := ^uintptr(0) &^ 511
	for what, errno := range map[string]syscall.Errno{
		"unaligned offset": call(syscall.SYS_PWRITE64, fd, good, 512, 100, 0, 0),
		"unaligned size":   call(syscall.SYS_PWRITE64, fd, good, 100, 0, 0, 0),
		"negative offset":  call(syscall.SYS_PWRITE64, fd, good, 512, huge, 0, 0),
		"large offset":     call(syscall.SYS_PWRITE64, fd, good, 512, 1<<40, 0, 0),
		"endless write":    call(syscall.SYS_PWRITE64, fd, good, huge, 0, 0, 0),
		"many vectors":     call(syscall.SYS_PWRITEV, fd, good, 1<<60, 0, 0, 0),
		"growth":           call(syscall.SYS_FTRUNCATE, fd, 1<<40, 0, 0, 0, 0),
		"punch beyond":     call(syscall.SYS_FALLOCATE, fd, punch, 0, 1<<40, 0, 0),
		"punch overflow":   call(syscall.SYS_FALLOCATE, fd, punch, 4096, huge, 0, 0),
		"punch unaligned":  call(syscall.SYS_FALLOCATE, fd, punch, 1, 511, 0, 0),
		"other descriptor": call(syscall.SYS_PWRITE64, fd+1, good, 512, 0, 0, 0),
	} {
		if errno == 0 {
			return fmt.Errorf("accepted %s", what)
		}
	}
	clear(page[:4096])
	if errno := call(syscall.SYS_PREAD64, fd, good, 4096, 1<<20, 0, 0); errno != 0 {
		return fmt.Errorf("read: %v", errno)
	}
	for i := range page[:4096] {
		if page[i] != byte(i*7) {
			return fmt.Errorf("byte %d changed", i)
		}
	}
	if errno := call(syscall.SYS_FDATASYNC, fd, 0, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("sync: %v", errno)
	}
	return nil
}

// scribble writes and discards all over a volume until something stops it.
func scribble(name string) error {
	fd, errno := openVolume(name)
	if errno != 0 {
		return errno
	}
	fmt.Println("scribbling")
	data := make([]byte, 64<<10)
	for n := uintptr(1); ; n++ {
		at := n * 2654435761 % 60 << 20
		data[n%4096] = byte(n)
		if errno := call(syscall.SYS_PWRITE64, fd, uintptr(unsafe.Pointer(&data[0])), 64<<10, at, 0, 0); errno != 0 {
			return errno
		}
		if n%5 == 0 {
			if errno := call(syscall.SYS_FALLOCATE, fd, 3, at, 1<<20, 0, 0); errno != 0 {
				return errno
			}
		}
		if n%7 == 0 {
			call(syscall.SYS_FDATASYNC, fd, 0, 0, 0, 0, 0)
		}
	}
}

// race has threads use one volume at the same time, each in its own part,
// while others close a volume under those that write to it.
func race(name, large, small string) error {
	fd, errno := openVolume(name)
	if errno != 0 {
		return errno
	}
	const part = 64 << 10
	var all sync.WaitGroup
	failed := make(chan error, 16)
	for id := range uintptr(6) {
		all.Go(func() {
			data, back := make([]byte, part), make([]byte, part)
			for n := range uintptr(60) {
				// Neighbours share chunks of 1 MiB, but not their halves.
				at := (n%5*3+id/2)<<20 + id%2<<19 + n%3*part
				for i := range data {
					data[i] = byte(uintptr(i)*(id+3) + n)
				}
				if errno := call(syscall.SYS_PWRITE64, fd, uintptr(unsafe.Pointer(&data[0])), part, at, 0, 0); errno != 0 {
					failed <- fmt.Errorf("write: %v", errno)
					return
				}
				switch n % 4 {
				case 0:
					if errno := call(syscall.SYS_FDATASYNC, fd, 0, 0, 0, 0, 0); errno != 0 {
						failed <- fmt.Errorf("sync: %v", errno)
						return
					}
				case 1: // zeros in the middle, and a whole chunk of its own
					clear(data[4096:12288])
					e1 := call(syscall.SYS_FALLOCATE, fd, 3, at+4096, 8192, 0, 0)
					if e1 == syscall.EBUSY { // a clone has the chunk as well
						e1 = call(syscall.SYS_PWRITE64, fd, uintptr(unsafe.Pointer(&data[4096])), 8192, at+4096, 0, 0)
					}
					e2 := call(syscall.SYS_FALLOCATE, fd, 3, (20+id)<<20, 1<<20, 0, 0)
					if e1 != 0 || e2 != 0 {
						failed <- fmt.Errorf("punch: %v, %v", e1, e2)
						return
					}
				case 2:
					call(syscall.SYS_PWRITE64, fd, uintptr(unsafe.Pointer(&data[0])), part, (20+id)<<20, 0, 0)
				}
				if errno := call(syscall.SYS_PREAD64, fd, uintptr(unsafe.Pointer(&back[0])), part, at, 0, 0); errno != 0 {
					failed <- fmt.Errorf("read: %v", errno)
					return
				}
				if string(data) != string(back) {
					failed <- fmt.Errorf("thread %d read something else in round %d", id, n)
					return
				}
			}
		})
	}
	var shared atomic.Uintptr
	shared.Store(1 << 20)
	var done atomic.Bool
	var others sync.WaitGroup
	for range 3 {
		others.Go(func() {
			data := make([]byte, part)
			for n := uintptr(0); !done.Load(); n++ { // which may fail
				call(syscall.SYS_PWRITE64, shared.Load(), uintptr(unsafe.Pointer(&data[0])), part, n*7%60<<20, 0, 0)
				// Go cannot interrupt a loop that is in system calls it does not
				// know about nearly all the time, and there may be as many of
				// these as CPUs.
				runtime.Gosched()
			}
		})
	}
	for n := range 300 {
		fd, errno := openVolume([]string{large, small}[n%2])
		if errno != 0 {
			failed <- fmt.Errorf("open in round %d: %v", n, errno)
			break
		}
		shared.Store(fd)
		runtime.Gosched()
		if errno := call(syscall.SYS_CLOSE, fd, 0, 0, 0, 0, 0); errno != 0 {
			failed <- fmt.Errorf("close: %v", errno)
			break
		}
	}
	done.Store(true)
	others.Wait()
	all.Wait()
	call(syscall.SYS_CLOSE, fd, 0, 0, 0, 0, 0)
	select {
	case err := <-failed:
		return err
	default:
		return nil
	}
}

// latency has the kernel do next to nothing, many times.
func latency() {
	var worst, sum time.Duration
	const calls = 400
	for range calls {
		begin := time.Now()
		call(syscall.SYS_SCHED_YIELD, 0, 0, 0, 0, 0, 0)
		took := time.Since(begin)
		worst, sum = max(worst, took), sum+took
		time.Sleep(time.Millisecond)
	}
	fmt.Println("mean", (sum / calls).Microseconds(), "worst", worst.Microseconds())
}

// replace has one thread replace a page again and again. After it has done
// so, no other thread may still see or change what was there.
func replace(more func() bool) error {
	n := runtime.GOMAXPROCS(0)
	failed := make(chan error, 1)
	var all sync.WaitGroup
	page, err := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return err
	}
	word := (*uint32)(unsafe.Pointer(&page[0]))
	var generation, stop atomic.Uint32
	for range max(n-1, 1) {
		all.Go(func() {
			for stop.Load() == 0 {
				before := generation.Load()
				got := atomic.LoadUint32(word)
				if after := generation.Load(); before&1 == 0 && after == before && got != before {
					select {
					case failed <- fmt.Errorf("generation %d: stale value %d", before, got):
					default:
					}
					return
				}
			}
		})
	}
	for g := uint32(2); more(); g += 2 {
		generation.Store(g - 1) // odd while it changes
		if errno := call(syscall.SYS_MADVISE, uintptr(unsafe.Pointer(word)), 4096, syscall.MADV_DONTNEED, 0, 0, 0); errno != 0 {
			return errno
		}
		if got := atomic.LoadUint32(word); got != 0 {
			return fmt.Errorf("a discarded page has %d", got)
		}
		atomic.StoreUint32(word, g)
		generation.Store(g)
	}
	stop.Store(1)
	all.Wait()
	select {
	case err := <-failed:
		return err
	default:
		return nil
	}
}

// crowd has threads on all CPUs share memory while it comes and goes.
func crowd(rounds int) error {
	const pages = 64
	n := runtime.GOMAXPROCS(0)
	var all sync.WaitGroup
	// Everybody touches the same new pages at once, and nobody's write is
	// lost. Then they go away, and so must every CPU's translation.
	for round := range rounds {
		m, err := syscall.Mmap(-1, 0, pages*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
		if err != nil {
			return err
		}
		var ready sync.WaitGroup
		start := make(chan bool)
		for id := range n {
			ready.Add(1)
			all.Go(func() {
				ready.Done()
				<-start
				for page := range pages {
					atomic.AddUint32((*uint32)(unsafe.Pointer(&m[page*4096])), 1)
					m[page*4096+64+id] = byte(round)
				}
			})
		}
		ready.Wait()
		close(start)
		all.Wait()
		for page := range pages {
			if got := *(*uint32)(unsafe.Pointer(&m[page*4096])); got != uint32(n) {
				return fmt.Errorf("round %d: page %d has %d of %d writes", round, page, got, n)
			}
		}
		if err := syscall.Munmap(m); err != nil {
			return err
		}
	}
	done := 0
	if err := replace(func() bool { done++; return done < rounds*10 }); err != nil {
		return err
	}
	// Threads wake each other in turn.
	a, b := make(chan int), make(chan int)
	all.Go(func() {
		for v := range a {
			b <- v + 1
		}
	})
	v := 0
	for range rounds * 20 {
		a <- v
		v = <-b
	}
	close(a)
	all.Wait()
	if v != rounds*20 {
		return fmt.Errorf("counted to %d", v)
	}
	return nil
}

// watch reads the clocks on every CPU until the wall clock has moved against
// the monotonic one, and a little longer. It must move once.
func watch() error {
	n := runtime.GOMAXPROCS(0)
	start := time.Now()
	moved := make(chan time.Duration, 64*n)
	failed := make(chan error, n)
	var stop atomic.Bool
	var all sync.WaitGroup
	for range n {
		all.Go(func() {
			// A wall clock without its monotonic part, and what is between them.
			between := func(t time.Time) time.Duration { return t.Round(0).Sub(start.Round(0)) - t.Sub(start) }
			last := start
			for !stop.Load() {
				now := time.Now()
				var ts [2]int64
				if errno := call(syscall.SYS_CLOCK_GETTIME, 0, uintptr(unsafe.Pointer(&ts)), 0, 0, 0, 0); errno != 0 {
					failed <- errno
					return
				}
				after := time.Now()
				kernel := time.Unix(ts[0], ts[1])
				if after.Round(0).After(now.Round(0)) && (kernel.Before(now.Round(0)) || kernel.After(after.Round(0))) {
					failed <- fmt.Errorf("the kernel has %v between %v and %v", kernel, now, after)
					return
				}
				if passed := now.Sub(last); passed < 0 || passed > 5*time.Second {
					failed <- fmt.Errorf("monotonic time moved by %v", passed)
					return
				}
				if by := between(now) - between(last); by.Abs() > time.Second {
					moved <- by
				}
				last = now
			}
		})
	}
	fmt.Println("watching")
	var first time.Duration
	var err error
	for i := range n {
		select {
		case by := <-moved:
			if i == 0 {
				first = by
			} else if (by - first).Abs() > time.Second {
				err = fmt.Errorf("one CPU moved by %v, another by %v", first, by)
			}
		case err = <-failed:
		case <-time.After(60 * time.Second):
			err = fmt.Errorf("%d of %d CPUs moved", i, n)
		}
		if err != nil {
			break
		}
	}
	time.Sleep(200 * time.Millisecond)
	stop.Store(true)
	all.Wait()
	select {
	case by := <-moved:
		err = fmt.Errorf("moved again, by %v", by)
	case err = <-failed:
	default:
	}
	if err == nil {
		fmt.Println("moved by", int64(first.Seconds()), "s on", n, "CPUs")
	}
	return err
}

// eat touches memory until the kernel has no more.
// hostileSockets tries to get at what belongs to other addresses. The other
// is one of them, and own says whether this program has one for itself. It
// ends with every socket in use.
func hostileSockets(other string, own bool) error {
	var foreign [4]byte
	if _, err := fmt.Sscanf(other, "%d.%d.%d.%d", &foreign[0], &foreign[1], &foreign[2], &foreign[3]); err != nil {
		return err
	}
	open := func(kind int) (int, error) {
		return syscall.Socket(syscall.AF_INET, kind|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0)
	}
	takeAll := func(fd int) error {
		return syscall.SetsockoptInt(fd, syscall.IPPROTO_IP, syscall.IP_TRANSPARENT, 1)
	}
	for _, kind := range []int{syscall.SOCK_STREAM, syscall.SOCK_DGRAM} {
		fd, err := open(kind)
		if err != nil {
			return err
		}
		for _, port := range []int{0, 80, 22} {
			if err := syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: foreign}); err != syscall.EADDRNOTAVAIL {
				return fmt.Errorf("bind to %s, port %d: %v", other, port, err)
			}
		}
		if err := takeAll(fd); own != (err == nil) {
			return fmt.Errorf("take all ports: %v", err)
		}
		again, err := open(kind)
		if err != nil {
			return err
		}
		if err := takeAll(again); err == nil {
			return fmt.Errorf("two sockets have all ports")
		}
		if kind == syscall.SOCK_STREAM {
			if err := syscall.Bind(again, &syscall.SockaddrInet4{Port: 22}); err != nil && own {
				return fmt.Errorf("a port that is in use at another address: %v", err)
			}
			if err := syscall.Listen(again, 1); own != (err == nil) {
				return fmt.Errorf("listen: %v", err)
			}
		}
	}
	n := 4
	for ; ; n++ {
		if _, err := open(syscall.SOCK_DGRAM); err == syscall.EMFILE {
			break
		} else if err != nil {
			return err
		}
	}
	if own && n != 127 {
		return fmt.Errorf("%d sockets", n)
	}
	return nil
}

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

var total uint32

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
		case "disk":
			name, foreign, _ := strings.Cut(arg, " ")
			if err := hostileDisk(name, foreign); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("disk survived")
			}
		case "sockets":
			other, own, _ := strings.Cut(arg, " ")
			if err := hostileSockets(other, own == "own"); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("sockets survived")
			}
		case "race":
			names := strings.Fields(arg)
			if err := race(names[0], names[1], names[2]); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("race over")
			}
		case "latency":
			latency()
		case "scribble":
			fmt.Println("FAIL:", scribble(arg))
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
		case "clock":
			if err := watch(); err != nil {
				fmt.Println("FAIL:", err)
			}
		case "eat":
			eat()
		case "crowd":
			rounds, _ := strconv.Atoi(arg)
			if err := crowd(rounds); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("crowd agrees on", runtime.GOMAXPROCS(0))
			}
		case "replace":
			end := time.Now().Add(2 * time.Second)
			if err := replace(func() bool { return time.Now().Before(end) }); err != nil {
				fmt.Println("FAIL:", err)
			} else {
				fmt.Println("replaced")
			}
		case "all": // the work below on every CPU
			var all sync.WaitGroup
			for range runtime.GOMAXPROCS(0) {
				all.Go(func() {
					sum := uint32(1)
					for range 1 << 30 {
						sum = sum*1664525 + 1013904223
					}
					atomic.AddUint32(&total, sum)
				})
			}
			all.Wait()
			fmt.Println("worked", total)
		case "spinall":
			for range runtime.GOMAXPROCS(0) - 1 {
				go func() {
					for {
					}
				}()
			}
			fmt.Println("spinning")
			for {
			}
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
