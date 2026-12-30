//go:build ignore

// The user program for the Capybara shell's network commands, and for remote
// management in manager.go. No Linux VM,
// external proxy, host files or host process are needed at runtime.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/nfs"
	"github.com/adrianliechti/capybara/internal/password"
)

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

// get returns the body of a successful response.
func get(ctx context.Context, url string) (io.ReadCloser, error) {
	roots, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
	pool := x509.NewCertPool()
	if err != nil || !pool.AppendCertsFromPEM(roots) {
		return nil, fmt.Errorf("missing root certificates")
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
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	return resp.Body, nil
}

// save writes a response of any size as it comes, for the kernel to put in a
// file. It gives up when nothing arrives for a while.
func save(w io.Writer, url string, patience time.Duration) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	timer := time.AfterFunc(patience, func() { cancel(fmt.Errorf("no data for %v", patience)) })
	defer timer.Stop()
	body, err := get(ctx, url)
	if err != nil {
		return cmp.Or(context.Cause(ctx), err)
	}
	defer body.Close()
	buf := make([]byte, 64<<10)
	for {
		n, err := body.Read(buf)
		timer.Reset(patience)
		if n > 0 {
			if _, err := w.Write(buf[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		} else if err != nil {
			return cmp.Or(context.Cause(ctx), err)
		}
	}
}

func wget(ctx context.Context, w io.Writer, url string) error {
	body, err := get(ctx, url)
	if err != nil {
		return err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, fs.MaxSize+1))
	if err != nil {
		return err
	}
	if len(data) > fs.MaxSize {
		return fmt.Errorf("response exceeds %d bytes, give it a file name", fs.MaxSize)
	}
	_, err = w.Write(data)
	return err
}

func command(ctx context.Context, w io.Writer, cmd, arg string) error {
	if cmd == "save" {
		return save(w, arg, 20*time.Second)
	}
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

func serveNFS(port string) error {
	ln, err := net.Listen("tcp4", ":"+port)
	if err != nil {
		return err
	}
	return nfs.New().Serve(context.Background(), ln, files.ShareControl)
}

func main() {
	switch os.Args[0] {
	case "mola", "/bin/mola", "timmy", "/bin/timmy":
		err := runLauncher(strings.TrimPrefix(os.Args[0], "/bin/"), os.Args[1:])
		var status console.ExitStatus
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
		if err != nil {
			if !errors.Is(err, console.ErrCommand) {
				fmt.Fprintln(os.Stderr, err)
			}
			os.Exit(1)
		}
		return
	case "help", "/bin/help":
		hostHelp()
		return
	case "system", "/bin/system":
		if err := runSystem(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "serve" {
		err = serve()
	} else if os.Args[1] == "nfsd" {
		err = serveNFS(os.Args[2])
	} else if os.Args[1] == "cloud" {
		err = joinCloud()
	} else if os.Args[1] == "web" {
		err = serveWeb()
	} else if os.Args[1] == "inspect" {
		var out string
		out, _, err = inspect(os.Args[2])
		if err == nil {
			_, err = io.WriteString(os.Stdout, out)
		}
	} else if os.Args[1] == "password" {
		err = password.Ask(os.Stdin, os.Stdout, password.Machine{Run: shell, Keyboard: keyboard, Wifi: wireless}, os.Args[2] == "first")
	} else if os.Args[1] == "wifi" {
		err = password.Wifi(os.Stdin, os.Stdout, password.Machine{Run: shell, Wifi: wireless}, strings.TrimPrefix(os.Args[2], "="))
	} else {
		err = command(context.Background(), os.Stdout, os.Args[1], os.Args[2])
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}
