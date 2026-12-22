//go:build baremetal && !qemugem

package main

const (
	uartData   = uart
	uartStatus = uart + 0x18
	txFull     = 1 << 5
	rxEmpty    = 1 << 4
)

// The PL011 baud divisor is UARTCLK / (16 * baud), with six fractional bits.
func initSerial() {
	const div = (uartHz*4 + 115200/2) / 115200
	write(uart+0x30, 0)
	write(uart+0x44, 0x7ff)
	write(uart+0x24, div>>6)
	write(uart+0x28, div&63)
	write(uart+0x2c, 0x70) // 8N1 and FIFO
	write(uart+0x30, 0x301)
}
