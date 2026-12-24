//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/shell"
)

const testVolume = "disk.test"

// diskCommand shows the disk, or fills a temporary volume and reads it back.
func diskCommand(args []byte) {
	op, args := shell.Word(args)
	size, args := shell.Word(args)
	mib := uint64(64)
	if len(size) != 0 {
		mib = parseNumber(size, uint64(len(imageChunks)))
	}
	switch {
	case len(op) == 0:
		printDisk()
		return
	case string(op) != "test" || mib == 0 || len(args) != 0:
		printText("usage: disk or disk test [MIB], up to 1024\n")
		return
	}
	lockStore()
	// One that exists may be somebody's, or left from a test that was cut off.
	if _, err := store.Find([]byte(testVolume)); err == fs.OK {
		unlockStore()
		printText("the test needs the name disk.test, see volume rm\n")
		return
	}
	err := store.Create([]byte(testVolume), fs.DiskVolume, mib<<20)
	created := err == fs.OK
	var h fs.Handle
	index := 0
	if created {
		if index, err = store.Find([]byte(testVolume)); err == fs.OK {
			err = store.Open(&h, index, imageChunks[:])
		}
	}
	unlockStore()
	same := true
	for _, write := range [...]bool{true, false} {
		if err == fs.OK {
			err = measure(&h, mib<<20, write, &same)
		}
	}
	if created {
		lockStore()
		store.Remove([]byte(testVolume))
		unlockStore()
	}
	if err == fs.Full {
		err = fs.NoSpace // for volumes
	}
	if err != fs.OK {
		printText("error: ")
		printText(err.String())
		put('\n')
	} else if !same {
		printText("ERROR: the disk returned other data than it got\n")
	}
}

// measure lets the other CPUs go on while the disk works, like a guest.
func measure(h *fs.Handle, size uint64, write bool, same *bool) fs.Result {
	c := thisCPU()
	at := diskBuffers + uintptr(c.index)*block.MaxTransfer
	buffer := bytesOf(at, block.MaxTransfer)
	words := unsafe.Slice((*uint64)(unsafe.Pointer(at)), block.MaxTransfer/8)
	seed := h.Size() ^ uint64(h.ID())<<32
	ticks := uint64(0)
	for done := uint64(0); done < size; done += block.MaxTransfer {
		c.leave()
		if write {
			for i := range words {
				words[i] = scramble(seed + done + uint64(i))
			}
		}
		lockStore()
		c.away = !capture.active // or others would print into the answer
		start := counter()
		var err fs.Result
		if write {
			err = store.Write(h, done, buffer)
		} else {
			err = store.Read(h, done, buffer)
		}
		if err == fs.OK && write && done+block.MaxTransfer == size {
			err = store.Flush()
		}
		ticks += counter() - start
		c.away = false
		unlockStore()
		if err != fs.OK {
			return err
		}
		if !write {
			for i := range words {
				*same = *same && words[i] == scramble(seed+done+uint64(i))
			}
		}
	}
	if write {
		printText("write ")
	} else {
		printText("read  ")
	}
	printNumber(size >> 20)
	printText(" MiB, ")
	printNumber(size / max(1, ticks/(frequency()/1000000)))
	printText(" MB/s\n")
	return fs.OK
}

// scramble makes numbers that have no pattern.
func scramble(n uint64) uint64 {
	n *= 0x9e3779b97f4a7c15
	n ^= n >> 32
	n *= 0xd6e8feb86659fd93
	return n ^ n>>32
}
