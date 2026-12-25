// Command echo is the network fixture in the Timmy integration registry.
package main

import (
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	tcp, err := net.Listen("tcp4", ":8888")
	if err != nil {
		log.Fatal(err)
	}
	udp, err := net.ListenPacket("udp4", ":9090")
	if err != nil {
		log.Fatal(err)
	}
	done := make(chan os.Signal, 1)
	signal.Notify(done, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		var data [4096]byte
		for {
			n, addr, err := udp.ReadFrom(data[:])
			if err != nil {
				return
			}
			udp.WriteTo(data[:n], addr)
		}
	}()
	go func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			fmt.Fprintln(c, "tcp reply")
			c.Close()
		}
	}()
	fmt.Println("echo service ready")
	<-done
	fmt.Println("echo service stopped")
}
