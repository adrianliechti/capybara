//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/media"
	"github.com/adrianliechti/capybara/internal/shell"
)

const testVolume = "disk.test"

// testDisk fills a temporary volume and reads it back.
func testDisk(args []byte) {
	size, args := shell.Word(args)
	ram := string(size) == "ram"
	if ram {
		size, args = shell.Word(args)
	}
	if ram || len(size) != 0 && size[0] == '/' {
		testFiles(size, args, ram)
		return
	}
	mib := uint64(64)
	if len(size) != 0 {
		mib = parseNumber(size, uint64(len(imageChunks)))
	}
	if mib == 0 || len(args) != 0 {
		commandError("usage: disk test [MIB], up to 1024\n")
		return
	}
	store.Lock()
	// One that exists may be somebody's, or left from a test that was cut off.
	if _, err := store.Find([]byte(testVolume)); err == fs.OK {
		store.Unlock()
		commandError("the test needs the name disk.test, see volume rm\n")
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
	store.Unlock()
	same := true
	for _, write := range [...]bool{true, false} {
		if err == fs.OK {
			err = measure(&h, mib<<20, write, &same)
		}
	}
	if created {
		store.Lock()
		store.Remove([]byte(testVolume))
		store.Unlock()
	}
	if err == fs.Full {
		err = fs.NoSpace // for volumes
	}
	if err != fs.OK {
		printError(err)
	} else if !same {
		commandError("ERROR: the disk returned other data than it got\n")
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
		store.Lock()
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
		store.Unlock()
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

// Only a private RAM test accepts /. Physical tests require the root
// of a mounted external filesystem and create a new ordinary file.
func testFiles(path, args []byte, ram bool) {
	m, rest := externalMount(path)
	size, tail := shell.Word(args)
	mib := uint64(4)
	if len(size) != 0 {
		mib = parseNumber(size, 64)
	}
	native := ram && string(path) == "/"
	if ram && (!native && (m == nil || len(rest) != 0) || len(tail) != 0 || mib == 0 || mib > 4) {
		commandError("usage: disk test ram / or /mnt/NAME [MIB], up to 4\n")
		return
	}
	if native {
		printText("WFS2")
	} else {
		if m == nil || len(rest) != 0 || len(tail) != 0 || mib == 0 || mib > 64 || m.System() == "APFS" && mib > 4 {
			commandError("usage: disk test /mnt/NAME [MIB], up to 64 or 4 for APFS\n")
			return
		}
		printText(m.System())
	}
	printText("  ")
	printNumber(mib)
	printText(" MiB, one request at a time\n")
	if ram {
		if native {
			printText("Fresh filesystem in RAM, source unchanged\n")
		} else {
			printText("RAM copy, source unchanged\n")
		}
		if r := measureRAM(m, mib); r == fs.Exists {
			commandError("error: the test needs the name " + media.TestFile + "\n")
		} else if r != fs.OK {
			printError(r)
		} else {
			printText("verified in RAM\n")
		}
		return
	}
	r, left := m.Profile(mib, fileTime(), counter, reportSpeed)
	if r == fs.Exists {
		commandError("error: the test needs the name " + media.TestFile + "\n")
	} else if r == fs.BadData {
		commandError("error: data verification failed\n")
	} else if r != fs.OK {
		printError(r)
	} else {
		printText("verified, test file removed\n")
	}
	if left {
		printText("check for " + media.TestFile + " on this disk\n")
	}
}

func reportSpeed(s media.Sample) {
	ticks := max(s.Ticks, 1)
	rate := s.Requests * s.Unit * frequency() / ticks
	printText(s.Operation)
	printText("  ")
	printNumber(s.Requests)
	printText(" x ")
	printNumber(s.Unit >> 10)
	printText(" KiB  ")
	printNumber(rate >> 20)
	put('.')
	fraction := ((rate & ((1 << 20) - 1)) * 1000) >> 20
	put('0' + byte(fraction/100))
	put('0' + byte(fraction/10%10))
	put('0' + byte(fraction%10))
	printText(" MiB/s  ")
	printNumber(s.Requests * frequency() / ticks)
	printText(" IOPS\n")
	d := s.Device
	if d.Reads+d.Writes+d.Flushes > 0 {
		printText("  device requests  ")
		printNumber(d.Reads)
		printText(" reads, ")
		printNumber(d.Writes)
		printText(" writes, ")
		printNumber(d.Flushes)
		printText(" flushes  ")
		printNumber(100 * (d.ReadTicks + d.WriteTicks + d.FlushTicks) / ticks)
		printText("% of time, including ")
		printNumber(100 * d.FlushTicks / ticks)
		printText("% flushing\n")
	}
}

var _ [blockSize - unsafe.Sizeof(media.RAMTest{})]byte
var _ [blockSize - unsafe.Sizeof(media.NativeRAMTest{})]byte
var _ [blockSize - media.TestSlabSize]byte

func measureRAM(m *external, mib uint64) fs.Result {
	var memory [media.TestSlabs + 1]uint64
	var slabs [media.TestSlabs][]byte
	r := fs.NoSpace
	for i := range memory {
		at := frames.Block()
		if at == 0 {
			break
		}
		memory[i] = at
		if i < len(slabs) {
			slabs[i] = physicalMemory(at, media.TestSlabSize)
		} else {
			b := physicalMemory(at, blockSize)
			clear(b)
			if m == nil {
				ram := (*media.NativeRAMTest)(unsafe.Pointer(&b[0]))
				r = ram.Measure(slabs, mib, fileTime(), counter, reportSpeed)
			} else {
				ram := (*media.RAMTest)(unsafe.Pointer(&b[0]))
				r = ram.Measure(&m.Volume, slabs, mib, fileTime(), counter, reportSpeed)
			}
		}
	}
	for _, at := range memory {
		if at != 0 {
			frames.ReleaseBlock(at)
		}
	}
	return r
}
