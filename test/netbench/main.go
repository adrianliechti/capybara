// Command netbench measures verified TCP payload throughput. Run the same
// executable on both ends, one listening and one connecting. All data is
// generated in memory. Directions are relative to the listener.
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"time"
)

const block = 64 << 10

type endpoint struct {
	listener *net.TCPListener
	peer     net.IP
	addr     string
	dialer   net.Dialer
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "netbench:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var e endpoint
	e.dialer.Timeout = 2 * time.Second
	if len(args) == 4 && args[0] == "connect" {
		if err := bindInterface(&e.dialer, args[3]); err != nil {
			return err
		}
		args = args[:3]
	}
	if !(len(args) == 3 && args[0] == "connect" || len(args) == 4 && args[0] == "listen") {
		return fmt.Errorf("use connect HOST:PORT MIB [INTERFACE] or listen HOST:PORT PEER_IP MIB")
	}
	e.addr = args[1]
	mib, err := strconv.Atoi(args[len(args)-1])
	if err != nil || mib < 1 || mib > 1024 {
		return fmt.Errorf("expected 1 to 1024 MiB per transfer")
	}
	parallel := 4
	if v := os.Getenv("NET_STREAMS"); v != "" {
		parallel, err = strconv.Atoi(v)
		// Every MiB has 16 blocks, divided evenly among the streams.
		if err != nil || parallel < 2 || (1<<20/block)%parallel != 0 {
			return fmt.Errorf("NET_STREAMS must be 2, 4, 8 or 16")
		}
	}
	if args[0] == "listen" {
		e.peer = net.ParseIP(args[2]).To4()
		if e.peer == nil {
			return fmt.Errorf("expected the IPv4 address of the peer")
		}
		addr, err := net.ResolveTCPAddr("tcp4", e.addr)
		if err != nil {
			return err
		}
		e.listener, err = net.ListenTCP("tcp4", addr)
		if err != nil {
			return err
		}
		defer e.listener.Close()
		fmt.Println("listening", e.listener.Addr())
	}
	return e.benchmark(mib, parallel)
}

func (e *endpoint) benchmark(mib, parallel int) error {
	samples := 0
	if v := os.Getenv("NET_PINGS"); v != "" {
		var err error
		samples, err = strconv.Atoi(v)
		if err != nil || samples < 0 || samples > 1000 {
			return fmt.Errorf("NET_PINGS must be 0 to 1000")
		}
	}
	for _, test := range []struct {
		direction string
		streams   int
	}{{"send", 1}, {"receive", 1}, {"send", parallel}, {"receive", parallel}, {"duplex", 2}} {
		if err := e.measure(test.direction, test.streams, mib); err != nil {
			return fmt.Errorf("%s with %d streams: %w", test.direction, test.streams, err)
		}
	}
	if samples > 0 {
		if err := e.latency(samples); err != nil {
			return fmt.Errorf("latency: %w", err)
		}
	}
	fmt.Println("all transfers verified")
	return nil
}

func (e *endpoint) connect() (*net.TCPConn, error) {
	if ln := e.listener; ln != nil {
		if err := ln.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
			return nil, err
		}
		for {
			c, err := ln.AcceptTCP()
			if err != nil {
				return nil, err
			}
			if c.RemoteAddr().(*net.TCPAddr).IP.Equal(e.peer) {
				return c, nil
			}
			c.Close()
		}
	}
	// A guest with a fixed address checks for conflicts before using it.
	end := time.Now().Add(10 * time.Second)
	for {
		c, err := e.dialer.Dial("tcp4", e.addr)
		if err == nil {
			return c.(*net.TCPConn), nil
		}
		if time.Now().After(end) {
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// The dialer identifies its streams before any of them carries data. The
// listener may accept them in a different order (important for duplex).
func identify(c net.Conn, listen bool, index, streams, mib int) (int, error) {
	h := [4]byte{byte(index), byte(streams), byte(mib >> 8), byte(mib)}
	if !listen {
		_, err := c.Write(h[:])
		return index, err
	}
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return 0, err
	}
	if int(h[0]) >= streams || int(h[1]) != streams || int(binary.BigEndian.Uint16(h[2:])) != mib {
		return 0, fmt.Errorf("transfer settings disagree")
	}
	return int(h[0]), nil
}

func (e *endpoint) measure(direction string, streams, mib int) error {
	listen := e.listener != nil
	conns := make([]*net.TCPConn, streams)
	for i := range conns {
		c, err := e.connect()
		if err != nil {
			return err
		}
		defer c.Close()
		if err := c.SetDeadline(time.Now().Add(max(90*time.Second, time.Duration(mib)*250*time.Millisecond))); err != nil {
			return err
		}
		id, err := identify(c, listen, i, streams, mib)
		if err != nil {
			return err
		}
		if conns[id] != nil {
			return fmt.Errorf("duplicate stream %d", id)
		}
		conns[id] = c
	}
	done := make(chan error, streams)
	// Start the listener's clock before releasing the dialer. In particular,
	// incoming data cannot accumulate while we accept the other connections.
	if !listen {
		var ready [1]byte
		if _, err := io.ReadFull(conns[0], ready[:]); err != nil {
			return err
		}
		if ready[0] != 1 {
			return fmt.Errorf("listener did not start the transfer")
		}
	}
	start := time.Now()
	if listen {
		if _, err := conns[0].Write([]byte{1}); err != nil {
			return err
		}
	}
	for i, c := range conns {
		send := direction == "send" || direction == "duplex" && i == 0
		go func() { done <- transfer(c, i, send == listen, mib*(1<<20/block)/streams) }()
	}
	for range streams {
		if err := <-done; err != nil {
			return err
		}
	}
	seconds := time.Since(start).Seconds()
	stats, err := localStats(conns)
	if err != nil {
		return err
	}
	fmt.Printf("TCP %s x%d, %d MiB in %.4f s, %.2f Mbit/s%s\n",
		direction, streams, mib, seconds, float64(mib)*8*(1<<20)/1e6/seconds, stats)
	return nil
}

// A stream-specific pattern and a block number catch cross-stream mixups,
// missing data and duplicate blocks. Include the final acknowledgment in
// the time so that writing to a local socket buffer never counts as delivery.
func transfer(c net.Conn, stream int, send bool, blocks int) error {
	want, got := make([]byte, block), make([]byte, block)
	for i := range want {
		want[i] = byte(i*37 + i/256 + stream)
	}
	for i := range blocks {
		binary.LittleEndian.PutUint64(want, uint64(i))
		if send {
			if _, err := c.Write(want); err != nil {
				return err
			}
		} else {
			if _, err := io.ReadFull(c, got); err != nil {
				return err
			}
			if !bytes.Equal(got, want) {
				return fmt.Errorf("stream %d block %d changed", stream, i)
			}
		}
	}
	if send {
		if _, err := io.ReadFull(c, got[:1]); err != nil {
			return err
		}
		if got[0] != 1 {
			return fmt.Errorf("stream %d was not verified", stream)
		}
		return nil
	}
	_, err := c.Write([]byte{1})
	return err
}
