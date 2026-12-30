//go:build ignore

// Run one static executable on Capybara or Linux. Measure first writes
// to ordinary pages, including a pattern that shares leaf page tables.
package main

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	page   = 4096
	length = 128 << 20
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func residency(b, v []byte) {
	_, _, err := syscall.RawSyscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&v[0])))
	if err != 0 {
		panic(err)
	}
}

func trial(data, vec []byte, workers, round int, kind string) {
	check(syscall.Madvise(data, syscall.MADV_DONTNEED))
	stride := 1
	if kind == "sparse" || kind == "probe" {
		stride = 16
	}
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	start := make(chan struct{})
	for i := range workers {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			part := len(data) / workers
			off, end, step := i*part, (i+1)*part, stride*page
			if kind == "striped" {
				off, end, step = i*page, len(data), workers*page
			}
			ready.Done()
			<-start
			for j := off; j < end; j += step {
				data[j] = byte(j/page%251 + 1)
				if kind == "probe" {
					residency(data[j:j+page], vec[j/page:j/page+1])
					if vec[j/page]&1 == 0 {
						panic("fresh page missing")
					}
				}
			}
			done.Done()
		}()
	}
	ready.Wait()
	now := time.Now()
	close(start)
	done.Wait()
	elapsed := time.Since(now)
	residency(data, vec)
	for i, b := range vec {
		if i%stride == 0 {
			if b&1 == 0 || data[i*page] != byte(i%251+1) || data[i*page+1] != 0 {
				panic("first write or clearing failed")
			}
		} else if b&1 != 0 {
			panic("untouched page became resident")
		}
	}
	count := len(vec) / stride
	fmt.Printf("memory %s workers %d pass %d pages %d ns %d %.3f M pages/s\n", kind, workers, round, count, elapsed.Nanoseconds(), float64(count)/elapsed.Seconds()/1e6)
}

func main() {
	debug.SetGCPercent(-1)
	if syscall.Getpagesize() != page {
		panic("need 4 KiB pages")
	}
	data, err := syscall.Mmap(-1, 0, length, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	check(err)
	check(syscall.Madvise(data, syscall.MADV_NOHUGEPAGE))
	vec := make([]byte, len(data)/page)
	for n := 1; n <= min(8, runtime.NumCPU()); n *= 2 {
		for _, kind := range []string{"dense", "striped", "sparse", "probe"} {
			if n == 1 && kind == "striped" {
				continue
			}
			for round := range 4 {
				trial(data, vec, n, round, kind)
			}
		}
	}
	check(syscall.Munmap(data))
	fmt.Println("all memory patterns verified")
}
