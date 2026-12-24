//go:build ignore

// The user program for the Capybara shell's network commands, and for remote
// management in manager.go. No Linux VM,
// external proxy, host files or host process are needed at runtime.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/fs"
)

//go:embed roots.pem
var roots []byte

func ping(w io.Writer, ip netip.Addr) error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), "icmp")
	defer f.Close()
	if err := syscall.Connect(fd, &syscall.SockaddrInet4{Addr: ip.As4()}); err != nil {
		return err
	}
	start := time.Now()
	if err := f.SetReadDeadline(start.Add(3 * time.Second)); err != nil {
		return err
	}
	// The kernel fills in the ICMP identifier and checksum.
	packet := [32]byte{8, 0, 0, 0, 0, 0, 0, 1}
	copy(packet[8:], "Capybara OS")
	if _, err := f.Write(packet[:]); err != nil {
		return err
	}
	var reply [1500]byte
	n, err := f.Read(reply[:])
	if err != nil {
		return err
	}
	if n != len(packet) || reply[0] != 0 || string(reply[6:n]) != string(packet[6:]) {
		return fmt.Errorf("invalid echo reply")
	}
	fmt.Fprintf(w, "%d bytes from %s in %.3f ms\n", n, ip, float64(time.Since(start))/float64(time.Millisecond))
	return nil
}

func wget(ctx context.Context, w io.Writer, url string) error {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(roots) {
		return fmt.Errorf("missing root certificates")
	}
	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("refusing HTTPS downgrade")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, fs.MaxSize+1))
	if err != nil {
		return err
	}
	if len(data) > fs.MaxSize {
		return fmt.Errorf("response exceeds %d bytes", fs.MaxSize)
	}
	_, err = w.Write(data)
	return err
}

func command(ctx context.Context, w io.Writer, cmd, arg string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if cmd == "wget" {
		return wget(ctx, w, arg)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", arg)
	if err != nil {
		return err
	}
	if len(ips) == 0 {
		return fmt.Errorf("no IPv4 address")
	}
	if cmd == "ping" {
		return ping(w, ips[0].Unmap())
	}
	for _, ip := range ips {
		fmt.Fprintln(w, ip.Unmap())
	}
	return nil
}

func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "serve" {
		err = serve(os.Args[2])
	} else {
		err = command(context.Background(), os.Stdout, os.Args[1], os.Args[2])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
