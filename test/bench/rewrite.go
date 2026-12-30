//go:build ignore

// Run on a writable disk on Linux or Capybara. Change every byte on
// every pass. Only the positioned writes and syncs are timed.
package main

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const (
	totalBytes = 64 << 20
	smallFile  = 16 << 20
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	data, got := make([]byte, totalBytes), make([]byte, 256<<10)
	state := uint32(12345)
	for i := range data {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		data[i] = byte(state)
	}
	for _, size := range []int{16 << 10, 64 << 10, 256 << 10} {
		for _, every := range []int{64, 1} {
			measure(data[:smallFile], got, size, every, 1)
		}
	}
	for _, every := range []int{64, 1} {
		measure(data[:smallFile], got, 256<<10, every, 16)
	}
	// Make one pass over a larger file with the same total byte count.
	for _, size := range []int{16 << 10, 256 << 10} {
		for _, every := range []int{64, 1} {
			measure(data, got, size, every, 1)
		}
	}
	// Aligned offsets need not come from aligned application memory.
	measure(data[1:smallFile+1], got, 16<<10, 64, 1)
	measure(data[1:smallFile+1], got, 256<<10, 64, 16)
	fmt.Println("all rewrites verified")
}

func measure(data, got []byte, size, every, parts int) {
	f, err := os.CreateTemp(".", "rewrite-*")
	check(err)
	defer os.Remove(f.Name())
	defer f.Close()
	n, err := f.Write(data)
	check(err)
	if n != len(data) {
		panic("short initial write")
	}
	check(f.Sync())
	fd := int(f.Fd())
	verify := func() {
		for at := 0; at < len(data); at += len(got) {
			n, err := f.ReadAt(got, int64(at))
			check(err)
			if n != len(got) || !bytes.Equal(data[at:at+len(got)], got) {
				panic("incorrect data after sync")
			}
		}
	}
	verify()
	// Present the same data as sixteen separate 16 KiB buffers.
	// Construct the vectors outside the timed section.
	var iov []syscall.Iovec
	if parts > 1 {
		part := size / parts
		iov = make([]syscall.Iovec, len(data)/part)
		for i := range iov {
			iov[i] = syscall.Iovec{Base: &data[i*part], Len: uint64(part)}
		}
	}
	passes := totalBytes / len(data)
	var elapsed time.Duration
	for pass := 1; pass <= passes; pass++ {
		for i := range data {
			data[i] ^= byte(pass)
		}
		start := time.Now()
		for off := 0; off < len(data); off += size {
			for {
				var n int
				var err error
				if parts == 1 {
					n, err = syscall.Pwrite(fd, data[off:off+size], int64(off))
				} else {
					at := off / size * parts
					done, _, errno := syscall.Syscall6(syscall.SYS_PWRITEV, uintptr(fd), uintptr(unsafe.Pointer(&iov[at])), uintptr(parts), uintptr(off), 0, 0)
					n = int(done)
					if errno != 0 {
						err = errno
					}
				}
				if err == syscall.EINTR {
					continue
				}
				check(err)
				if n != size {
					panic("short positioned write")
				}
				break
			}
			if (off+size)%(every*size) == 0 || off+size == len(data) {
				check(f.Sync())
			}
		}
		elapsed += time.Since(start)
		verify()
	}
	total := passes * len(data)
	skew := uintptr(unsafe.Pointer(&data[0])) % 16
	fmt.Printf("rewrite MiB %d bytes %d buffers %d source +%d sync every %d writes %d ns %d MiB/s %.2f\n",
		len(data)>>20, size, parts, skew, every, total/size, elapsed.Nanoseconds(), float64(total)/(1<<20)/elapsed.Seconds())
}
