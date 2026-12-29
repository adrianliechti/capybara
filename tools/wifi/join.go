//go:build libusb

package main

import (
	"fmt"
	"os"
	"time"

	"github.com/adrianliechti/capybara/internal/netstack"
	"github.com/adrianliechti/capybara/internal/wifi"
	"golang.org/x/term"
)

// join connects, gets an address and answers pings.
func join(s *wifi.Station, turn func() []byte, name []byte) {
	fmt.Print("Password (empty for an open network): ")
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		fail("read password: ", err)
	}
	var key *wifi.Key
	if len(password) > 0 {
		k, ok := wifi.NewKey(password, name)
		clear(password)
		if !ok {
			fail("a password has 8 to 63 bytes")
		}
		key = &k
	}
	if !s.Join(name, key, now()) {
		fail("the name is not valid")
	}
	stack := new(netstack.Stack)
	last, up := wifi.State(255), false
	names := [...]string{"idle", "scanning", "authenticating", "associating", "proving the password", "up"}
	for end := time.Now().Add(duration()); time.Now().Before(end); {
		packet := turn()
		if s.State != last {
			last = s.State
			fmt.Printf("%6d ms  %s  %s\n", now(), names[last], s.Failure)
			if last == wifi.Up {
				stack.StartDHCP(s, s.MAC, 1+now(), uint64(now()))
			}
		}
		if last != wifi.Up {
			continue
		}
		if packet != nil {
			stack.Input(packet)
		}
		stack.Poll(uint64(now()))
		if stack.Up() && !up {
			up = true
			a, g := stack.Address, stack.Gateway
			fmt.Printf("%6d ms  address %d.%d.%d.%d  gateway %d.%d.%d.%d\n", now(),
				byte(a>>24), byte(a>>16), byte(a>>8), byte(a), byte(g>>24), byte(g>>16), byte(g>>8), byte(g))
			fmt.Println("It answers pings from other computers until the end.")
		}
	}
	fmt.Printf("received %d, sent %d\n", stack.Received, stack.Sent)
	s.Leave()
}

// duration is 30 s, or what JOIN_SECONDS says.
func duration() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("JOIN_SECONDS") + "s"); err == nil {
		return d
	}
	return 30 * time.Second
}
