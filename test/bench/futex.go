//go:build ignore

// Compare private futex wake attempts, wakes and requeues. Run the same
// executable on Capybara and Linux. Time includes the Go syscall entry
// and scheduling, with OS threads started before each timed section.
package main

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	rounds  = 4096
	moves   = 1024
	wait    = 128 // FUTEX_WAIT_PRIVATE
	wake    = 129 // FUTEX_WAKE_PRIVATE
	requeue = 132 // FUTEX_CMP_REQUEUE_PRIVATE
)

type token struct {
	value, target uint32
	_             [120]byte // independent pairs on distinct cache lines
}

func handoffs(t *token, side uint32) int {
	word := uintptr(unsafe.Pointer(&t.value))
	timeout := syscall.Timespec{Sec: 10}
	wakes := 0
	for want := side; want < 2*rounds; want += 2 {
		for {
			got := atomic.LoadUint32(&t.value)
			if got == want {
				break
			}
			if got+1 != want {
				panic("out of turn")
			}
			_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, word, wait, uintptr(got), uintptr(unsafe.Pointer(&timeout)), 0, 0)
			if e != 0 && e != syscall.EAGAIN && e != syscall.EINTR {
				panic(e)
			}
		}
		atomic.StoreUint32(&t.value, want+1)
		n, _, e := syscall.RawSyscall(syscall.SYS_FUTEX, word, wake, 1)
		if e != 0 || n > 1 {
			panic("futex wake failed")
		}
		wakes += int(n)
	}
	return wakes
}

func move(t *token) (uintptr, syscall.Errno) {
	n, _, e := syscall.RawSyscall6(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(&t.value)), requeue, 0, 1, uintptr(unsafe.Pointer(&t.target)), 0)
	return n, e
}

// Every successful wake must find a queued waiter. In the requeue
// test, first move it to a second word without waking it.
func wakeOne(t *token, transfer bool) bool {
	word := &t.value
	if transfer {
		n, e := move(t)
		if e != 0 || n > 1 {
			panic("invalid requeue")
		}
		if n == 0 {
			return false
		}
		word = &t.target
	}
	n, _, e := syscall.RawSyscall(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(word)), wake, 1)
	if e != 0 || n > 1 {
		panic("invalid queued wake")
	}
	// A signal can interrupt the waiter between the two calls.
	return n == 1
}

func queued(t *token, side uint32, transfer bool) (wakes, retries int) {
	if side == 0 {
		timeout := syscall.Timespec{Sec: 10}
		for i := 0; i < moves; {
			_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(&t.value)), wait, 0, uintptr(unsafe.Pointer(&timeout)), 0, 0)
			if e == syscall.EINTR {
				continue
			}
			if e != 0 {
				panic(e)
			}
			i++
		}
		return 0, 0
	}
	deadline := time.Now().Add(10 * time.Second)
	for wakes < moves {
		if wakeOne(t, transfer) {
			wakes++
			continue
		}
		if time.Now().After(deadline) {
			panic("queued wake stalled")
		}
		retries++
		syscall.RawSyscall(syscall.SYS_SCHED_YIELD, 0, 0, 0)
	}
	return wakes, retries
}

func trial(pairs, pass int, name string) {
	parked := name != "handoff"
	tokens := make([]token, pairs)
	wakes := make([]int, 2*pairs)
	retries := make([]int, 2*pairs)
	var ready, done sync.WaitGroup
	start := make(chan struct{})
	ready.Add(len(wakes))
	done.Add(len(wakes))
	for i := range wakes {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ready.Done()
			<-start
			if parked {
				wakes[i], retries[i] = queued(&tokens[i/2], uint32(i%2), name == "requeue")
			} else {
				wakes[i] = handoffs(&tokens[i/2], uint32(i%2))
			}
			done.Done()
		}()
	}
	ready.Wait()
	begin := time.Now()
	close(start)
	done.Wait()
	elapsed := time.Since(begin)
	slept, missed := 0, 0
	for i := range tokens {
		if !parked && tokens[i].value != 2*rounds {
			panic("missing handoff")
		}
		slept += wakes[2*i] + wakes[2*i+1]
		missed += retries[2*i+1]
	}
	operations := 2 * pairs * rounds
	if parked {
		operations = pairs * moves
		if slept != operations {
			panic("missing queued wake")
		}
	}
	fmt.Printf("futex %s pairs %d pass %d operations %d wakes %d ns %d retries %d\n", name, pairs, pass, operations, slept, elapsed.Nanoseconds(), missed)
}

func main() {
	n, e := move(new(token))
	if e == syscall.ENOSYS {
		fmt.Println("futex requeue unavailable")
	} else if e != 0 || n != 0 {
		panic("unexpected requeue result")
	}
	for n := 1; n <= min(runtime.NumCPU(), 8); n *= 2 {
		runtime.GOMAXPROCS(max(runtime.NumCPU(), 2*n))
		for pass := 0; pass <= 3; pass++ {
			trial(n, pass, "handoff")
			trial(n, pass, "park")
			if e == 0 {
				trial(n, pass, "requeue")
			}
		}
	}
	fmt.Println("all futex handoffs verified")
}
