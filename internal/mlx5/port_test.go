package mlx5

import (
	"slices"
	"testing"
)

func TestLinkInspection(t *testing.T) {
	d, a := startTest(t)
	a.uplink = true
	start := len(a.calls)
	if up, msg := d.Link(); msg != "" || up {
		t.Fatal("virtual port", up, msg)
	}
	if up, msg := d.Uplink(); msg != "" || !up {
		t.Fatal("physical port", up, msg)
	}
	for _, rate := range []uint16{0, 10, 100, 250, 500} {
		a.rate = rate
		if mbps, msg := d.LinkMbps(); msg != "" || mbps != uint32(rate)*100 {
			t.Fatalf("field %d returned %d Mbit/s, %q", rate, mbps, msg)
		}
	}
	if !slices.Equal(a.calls[start:], []uint16{0x750, 0x750, 0x805, 0x805, 0x805, 0x805, 0x805}) || d.active || d.used != 0 {
		t.Fatal("unexpected packet setup", a.calls[start:])
	}
	a.fail = 0x805
	if mbps, msg := d.LinkMbps(); mbps != 0 || msg == "" {
		t.Fatal("reused a stale rate after a failed query")
	}
	a.fail = 0
	if why := d.Stop(); why != "" || len(a.pages) != 0 {
		t.Fatal("inspection shutdown", why)
	}
	start = len(a.calls)
	if _, msg := d.Uplink(); msg == "" {
		t.Fatal("reported uplink after teardown")
	}
	if rate, msg := d.LinkMbps(); rate != 0 || msg == "" || len(a.calls) != start {
		t.Fatal("accessed the adapter after teardown")
	}
}

func TestIsolationChecksBothPorts(t *testing.T) {
	d, a := startTest(t)
	a.uplink = true
	if d.OpenQueues(true) == "" || d.active || d.used != 0 {
		t.Fatal("opened loopback on a live uplink")
	}
	a.uplink = false
	a.invalidState = true
	if d.OpenQueues(true) == "" || d.used != 0 {
		t.Fatal("accepted an unknown physical state")
	}
	a.invalidState = false
	a.fail = 0x750
	if d.OpenQueues(true) == "" || d.used != 0 {
		t.Fatal("accepted a failed state query")
	}
	a.fail = 0
	d.blockedLoopback = true
	if d.OpenQueues(true) == "" || d.used != 0 {
		t.Fatal("ignored local loopback policy")
	}
	d.blockedLoopback = false
	if why := d.OpenQueues(true); why != "" {
		t.Fatal(why)
	}
	a.uplink = true
	if why := d.Check(1); why == "" || a.posted != 0 {
		t.Fatal("sent traffic after link change", why, a.posted)
	}
	if why := d.Stop(); why != "" || len(a.pages) != 0 {
		t.Fatal(why)
	}
}
