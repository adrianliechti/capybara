//go:build ignore

// Run on either Linux or Capybara. Each worker has a pipe to itself.
// No other thread needs to wake up for a read or write to complete.
package main

import (
	"bytes"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
)

func main() {
	for _, workers := range []int{1, 2, 4, 8} {
		if workers <= runtime.NumCPU() {
			measure(workers)
		}
	}
	fmt.Println("all pipe transfers verified")
}

func measure(workers int) {
	const rounds = 40000
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	for i := range workers {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			var fd [2]int
			if err := syscall.Pipe(fd[:]); err != nil {
				panic(err)
			}
			defer syscall.Close(fd[0])
			defer syscall.Close(fd[1])
			var src, dst [1024]byte
			for j := range src {
				src[j] = byte(i + j)
			}
			ready.Done()
			<-start
			for j := range rounds {
				src[0] = byte(j)
				if n, err := syscall.Write(fd[1], src[:]); err != nil || n != len(src) {
					panic(fmt.Sprintf("write got %d bytes, %v", n, err))
				}
				if n, err := syscall.Read(fd[0], dst[:]); err != nil || n != len(dst) || !bytes.Equal(src[:], dst[:]) {
					panic(fmt.Sprintf("read failed verification after %d bytes, %v", n, err))
				}
			}
			done.Done()
		}()
	}
	ready.Wait()
	before := time.Now()
	close(start)
	done.Wait()
	elapsed := time.Since(before)
	fmt.Printf("pipe x%d, %d verified 1 KiB round trips in %.6f s, %.0f/s\n",
		workers, rounds*workers, elapsed.Seconds(), float64(rounds*workers)/elapsed.Seconds())
}
