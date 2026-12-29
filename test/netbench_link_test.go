//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// A slow link between QEMU's two stream backends. Each direction has
// its own transmission clock and room for 64 full Ethernet frames.
// The propagation delay is additional to serialization and queueing.
type line struct {
	rate  int
	free  time.Time
	drops int
}

func (l *line) schedule(now time.Time, n int) (time.Time, bool) {
	// QEMU supplies an Ethernet frame without its CRC. Include padding,
	// CRC, preamble and the gap between frames in the time on the wire.
	const full = 1514 + 24
	duration := func(bytes int) time.Duration {
		return time.Duration(bytes) * 8 * time.Microsecond / time.Duration(l.rate)
	}
	start := l.free
	if start.Before(now) {
		start = now
	}
	end := start.Add(duration(max(60, n) + 24))
	if end.Sub(now) > duration(64*full) {
		l.drops++
		return time.Time{}, false
	}
	l.free = end
	return end.Add(350 * time.Microsecond), true
}

// Read and schedule even while the other end is waiting for delivery.
// Otherwise backpressure across the Unix socket would hide packet loss.
func (l *line) forward(src, dst net.Conn) {
	type packet struct {
		when  time.Time
		n     int
		frame [4 + 1518]byte // four-byte big-endian length, then the frame
	}
	queue := make(chan packet, 1200) // even a queue full of minimum-size frames
	done := make(chan struct{})
	go func() {
		defer close(done)
		for p := range queue {
			time.Sleep(time.Until(p.when))
			if _, err := dst.Write(p.frame[:p.n]); err != nil {
				return
			}
		}
	}()
	defer func() { close(queue); <-done }()
	var p packet
	for {
		if _, err := io.ReadFull(src, p.frame[:4]); err != nil {
			return
		}
		p.n = 4 + int(binary.BigEndian.Uint32(p.frame[:4]))
		if p.n < 4+14 || p.n > len(p.frame) {
			return
		}
		if _, err := io.ReadFull(src, p.frame[4:p.n]); err != nil {
			return
		}
		when, ok := l.schedule(time.Now(), p.n-4)
		if !ok {
			continue
		}
		p.when = when
		select {
		case queue <- p:
		case <-done:
			return
		}
	}
}

// Connect each machine as it boots. With no rate limit the machines
// connect to each other directly and none of the data enters this process.
func limitedLink(t *testing.T, path string, rate int) func() {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	var ends []net.Conn
	lines := [2]line{{rate: rate}, {rate: rate}}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		for _, end := range ends {
			end.Close()
		}
		wg.Wait()
		t.Logf("Link %d Mbit/s, dropped %d frames from listener, %d from dialer", rate, lines[0].drops, lines[1].drops)
	})
	return func() {
		t.Helper()
		if err := ln.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		c, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		ends = append(ends, c)
		if len(ends) == 2 {
			for i := range lines {
				wg.Go(func() { lines[i].forward(ends[i], ends[1-i]) })
			}
		}
	}
}

func TestLinkQueue(t *testing.T) {
	l := line{rate: 100}
	now := time.Unix(0, 0)
	const wireTime = 1538 * 80 * time.Nanosecond
	for i := 1; i <= 64; i++ {
		at, ok := l.schedule(now, 1514)
		if !ok || at.Sub(now) != 350*time.Microsecond+time.Duration(i)*wireTime {
			t.Fatal("bad delivery time", i, at.Sub(now))
		}
	}
	if _, ok := l.schedule(now, 1514); ok {
		t.Fatal("accepted a frame on a full queue")
	}
	if _, ok := l.schedule(now.Add(wireTime), 1514); !ok || l.drops != 1 {
		t.Fatal("failed to reuse space")
	}
	now = l.free.Add(time.Second)
	if at, ok := l.schedule(now, 42); !ok || at.Sub(now) != 350*time.Microsecond+84*80*time.Nanosecond {
		t.Fatal("short frame did not include padding", at.Sub(now))
	}
}

func TestLinkFrames(t *testing.T) {
	src, in := net.Pipe()
	out, dst := net.Pipe()
	defer src.Close()
	defer dst.Close()
	deadline := time.Now().Add(3 * time.Second)
	src.SetDeadline(deadline)
	dst.SetDeadline(deadline)
	l := line{rate: 100}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer in.Close()
		defer out.Close()
		l.forward(in, out)
	}()
	var frames []byte
	for _, size := range []int{42, 1514, 77} {
		frames = binary.BigEndian.AppendUint32(frames, uint32(size))
		frames = append(frames, bytes.Repeat([]byte{byte(size)}, size)...)
	}
	// Both a split header and several frames in one write.
	for _, part := range [][]byte{frames[:2], frames[2:]} {
		if _, err := src.Write(part); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()
	got, err := io.ReadAll(dst)
	if err != nil || !bytes.Equal(got, frames) {
		t.Fatal("bad forwarded frames", len(got), err)
	}
	<-done
	if l.drops != 0 {
		t.Fatal("unexpected queue overflow")
	}
}
