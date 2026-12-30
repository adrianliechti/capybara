package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"slices"
	"time"
)

// Time a verified eight-byte request and reply on an established connection.
// After a burst, the reply to the burst itself is outside the timed interval.
// After a pause, the next request must wake the peer without any other traffic.
func (e *endpoint) latency(samples int) error {
	c, err := e.connect()
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(90 * time.Second)); err != nil {
		return err
	}
	listen := e.listener != nil
	want, got := make([]byte, block), make([]byte, block)
	for i := range want {
		want[i] = byte(i*73 + i/256)
	}
	seq := uint64(samples) << 32
	exchange := func(n int) error {
		seq++
		binary.LittleEndian.PutUint64(want, seq)
		return echo(c, listen, want[:n], got[:n])
	}
	times := make([]time.Duration, samples)
	for _, phase := range []string{"steady", "burst", "idle"} {
		for i := -1; i < samples; i++ {
			switch phase {
			case "burst":
				if err := exchange(block); err != nil {
					return err
				}
			case "idle":
				if listen {
					time.Sleep(2 * time.Millisecond)
				}
			}
			start := time.Now()
			if err := exchange(8); err != nil {
				return err
			}
			if i >= 0 {
				times[i] = time.Since(start)
			}
		}
		if listen {
			slices.Sort(times)
			percentile := func(n int) float64 { return float64(times[(samples*n-1)/100]) / float64(time.Microsecond) }
			fmt.Printf("TCP latency %s, %d samples, p50 %.2f us, p95 %.2f us, p99 %.2f us, max %.2f us\n", phase, samples, percentile(50), percentile(95), percentile(99), percentile(100))
		}
	}
	fmt.Println("all latency probes verified")
	return nil
}

func echo(c net.Conn, listen bool, want, got []byte) error {
	if listen {
		if _, err := c.Write(want); err != nil {
			return err
		}
		want, got = want[:8], got[:8]
	}
	if _, err := io.ReadFull(c, got); err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("latency probe changed")
	}
	if !listen {
		_, err := c.Write(got[:8])
		return err
	}
	return nil
}
