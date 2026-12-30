//go:build integration

package test

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

// A slow link between QEMU's two stream backends. Each direction has
// its own transmission clock and a queue measured in full frames.
// The propagation delay is additional to serialization and queueing.
type line struct {
	rate, frames int
	delay        time.Duration
	free         time.Time
	drops        int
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
	if end.Sub(now) > duration(l.frames*full) {
		l.drops++
		return time.Time{}, false
	}
	l.free = end
	return end.Add(l.delay), true
}

// Read and schedule even while the other end is waiting for delivery.
// Otherwise backpressure across the Unix socket would hide packet loss.
func (l *line) forward(src, dst net.Conn) {
	type packet struct {
		when  time.Time
		n     int
		frame [4 + 1518]byte // four-byte big-endian length, then the frame
	}
	// Keep serialized frames in flight during propagation as well as
	// frames waiting to transmit. Both directions have independent clocks.
	queue := make(chan packet, max(1200, l.frames+int(l.delay/time.Microsecond)*l.rate/(84*8)+1))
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

func linkConfig(t *testing.T, rate int) line {
	t.Helper()
	option := func(name string, fallback, low, high int) int {
		t.Helper()
		value := os.Getenv(name)
		if value == "" {
			return fallback
		}
		n, err := strconv.Atoi(value)
		if err != nil || n < low || n > high {
			t.Fatalf("%s must be between %d and %d", name, low, high)
		}
		if rate == 0 && n != fallback {
			t.Fatalf("%s requires bench-net-pair with NET_RATE greater than zero", name)
		}
		return n
	}
	return line{rate: rate, frames: option("NET_QUEUE", 64, 1, 4096),
		delay: time.Duration(option("NET_DELAY_US", 350, 0, 50000)) * time.Microsecond}
}

// Connect each machine as it boots. With no rate limit the machines
// connect to each other directly and none of the data enters this process.
func limitedLink(t *testing.T, path string, config line) func() {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	var ends []net.Conn
	lines := [2]line{config, config}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		for _, end := range ends {
			end.Close()
		}
		wg.Wait()
		t.Logf("Link %d Mbit/s, dropped %d frames from listener, %d from dialer (%s each way, queue %d frames)", config.rate, lines[0].drops, lines[1].drops, config.delay, config.frames)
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
	l := line{rate: 100, frames: 64, delay: 350 * time.Microsecond}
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

func TestLinkDelay(t *testing.T) {
	t.Setenv("NET_DELAY_US", "5000")
	t.Setenv("NET_QUEUE", "2")
	l := linkConfig(t, 1000)
	now := time.Unix(0, 0)
	const frame = 1538 * 8 * time.Nanosecond
	for i := 1; i <= 2; i++ {
		at, ok := l.schedule(now, 1514)
		if !ok || at.Sub(now) != 5*time.Millisecond+time.Duration(i)*frame {
			t.Fatalf("frame %d scheduled for %s", i, at.Sub(now))
		}
	}
	if _, ok := l.schedule(now, 1514); ok {
		t.Fatal("accepted a third queued frame")
	}
	if _, ok := l.schedule(now.Add(frame), 1514); !ok {
		t.Fatal("propagating frame still held a queue slot")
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
	l := line{rate: 100, frames: 64, delay: 350 * time.Microsecond}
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
