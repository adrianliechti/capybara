package netstack

import (
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

// Include short IPv4 headers, odd payloads, nonzero pseudo-header
// seeds, and unaligned starts in Ethernet receive buffers.
func TestPacketChecksum(t *testing.T) {
	r := rand.New(rand.NewPCG(935, 27))
	var buf [MTU + 16]byte
	for _, random := range []bool{false, true} {
		for i := range buf {
			buf[i] = 0xff
			if random {
				buf[i] = byte(r.Uint32())
			}
		}
		for n := 0; n <= MTU; n++ {
			start := n % 16
			data := buf[start : start+n : start+n]
			seed := r.Uint32N(6 * 65535)
			ref := seed
			for j := 0; j+1 < len(data); j += 2 {
				ref += uint32(binary.BigEndian.Uint16(data[j:]))
			}
			if n%2 != 0 {
				ref += uint32(data[n-1]) << 8
			}
			for ref > 65535 {
				ref = ref>>16 + ref&65535
			}
			if got := checksum(data, seed); got != ^uint16(ref) {
				t.Fatalf("length %d, start %d, got %x, want %x", n, start, got, ^uint16(ref))
			}
		}
	}
}

func BenchmarkPacketChecksum(b *testing.B) {
	var frame [MTU + 14]byte
	for i := range frame {
		frame[i] = byte(i + 13)
	}
	for _, op := range []struct {
		name string
		size int
	}{{"Header", 20}, {"TCP", MTU - 20}} {
		b.Run(op.name, func(b *testing.B) {
			data := frame[14 : 14+op.size]
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				checksum(data, 1234)
			}
		})
	}
}
