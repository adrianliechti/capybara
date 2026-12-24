//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/shell"
)

// timeServer is a file with the server to ask, as HOST[:PORT], or off.
const timeServer = "time.server"

// built is when the kernel was, in seconds since 1970. The linker sets it.
var built string

var (
	timeClient netstack.TimeClient
	clockless  bool   // the machine did not know the time
	corrected  uint64 // when a server set the clock, or zero
	correction int64  // by how much, both in nanoseconds
)

// initTime starts from the machine's own clock, which has whole seconds.
func initTime() {
	for i := 0; i < len(built); i++ {
		timeClient.Built = timeClient.Built*10 + uint64(built[i]-'0')
	}
	system.scale = 1e9 << 32 / frequency()
	now := wallTime()
	if now < timeClient.Built {
		now, clockless = timeClient.Built, true
	}
	system.setWall(now*1e9 - system.nanoseconds(counter()))
}

// superviseTime keeps the wall clock right while there is a network. Nobody
// waits for it.
func superviseTime() {
	c, now := &timeClient, system.nanoseconds(counter())
	if wall, ok := c.Poll(&network, now); ok {
		corrected, correction = now, int64(wall-system.wall)
		system.setWall(wall)
		setWallTime((wall + now + 5e8) / 1e9)
	}
	// The shell may be using a file while it waits for a program.
	if !c.Busy() && now >= c.Next && network.Up() && foreground == nil {
		askTime(now)
	}
}

func askTime(now uint64) {
	nonce := counter()
	randomBytes(unsafe.Slice((*byte)(unsafe.Pointer(&nonce)), 8))
	server, _ := volume.Read([]byte(timeServer))
	timeClient.Start(&network, server, nonce, now)
}

func dateCommand(args []byte) {
	op, extra := shell.Word(args)
	c, now := &timeClient, system.nanoseconds(counter())
	switch {
	case len(op) == 0:
	case string(op) != "sync" || len(extra) != 0:
		printText("usage: date [sync]\n")
		return
	case !network.Up():
		printText("network offline\n")
		return
	default:
		askTime(now)
	}
	printDate((now + system.wall) / 1e9)
	printText(" UTC\nsource  ")
	switch {
	case corrected != 0:
		printText("a time server, ")
		printSpan(now - corrected)
		printText(" ago, corrected by ")
		by := uint64(correction)
		if correction < 0 {
			by = -by
			put('-')
		} else {
			put('+')
		}
		printNumber(by / 1e9)
		put('.')
		printDigits(by/1e6%1000, 100)
		printText(" s")
	case clockless:
		printText("the date of this build, as the machine does not know the time")
	default:
		printText("the machine's clock")
	}
	printText("\nserver  ")
	switch {
	case c.Next == ^uint64(0):
		printText("off, by the file ")
		printText(timeServer)
	case c.Server.Port == 0:
		printText("none before there is a network")
	default:
		printServer(c)
		if c.Busy() {
			printText(", asked now")
			break
		}
		if c.Problem != "" {
			printText(", ")
			printText(c.Problem)
		}
		printText(", again in ")
		printSpan(c.Next - min(c.Next, now))
	}
	put('\n')
}

func printServer(c *netstack.TimeClient) {
	printBytes(c.Name())
	if c.Server.IP != 0 {
		if len(c.Name()) != 0 {
			put(' ')
		}
		printIP(c.Server.IP)
	}
	if c.Server.Port != 123 {
		put(':')
		printNumber(uint64(c.Server.Port))
	}
}

func printDate(seconds uint64) {
	year, month, day := netstack.Date(seconds)
	printDigits(uint64(year), 1000)
	put('-')
	printDigits(uint64(month), 10)
	put('-')
	printDigits(uint64(day), 10)
	put(' ')
	printDigits(seconds/3600%24, 10)
	put(':')
	printDigits(seconds/60%60, 10)
	put(':')
	printDigits(seconds%60, 10)
}

// printDigits writes a number with leading zeros from a unit on.
func printDigits(n, unit uint64) {
	for ; unit != 0; unit /= 10 {
		put(byte(n/unit%10) + '0')
	}
}

func printSpan(ns uint64) {
	switch s := ns / 1e9; {
	case s < 120:
		printNumber(s)
		printText(" s")
	case s < 7200:
		printNumber(s / 60)
		printText(" min")
	default:
		printNumber(s / 3600)
		printText(" h")
	}
}
