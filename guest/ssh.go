//go:build ignore

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/api"
	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/sshd"
	"golang.org/x/crypto/ssh"
)

func hostKey() (ssh.Signer, error) {
	text, err := shell("cat ssh.key")
	if err != nil {
		return nil, err
	}
	var key ed25519.PrivateKey
	if text == "error: file not found\n" {
		_, key, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if err = quiet("write ssh.key " + base64.StdEncoding.EncodeToString(key.Seed())); err != nil {
			return nil, err
		}
	} else {
		seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, errors.New("cannot read SSH host key")
		}
		key = ed25519.NewKeyFromSeed(seed)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	fingerprint := ssh.FingerprintSHA256(signer.PublicKey())
	previous, err := shell("cat ssh.print")
	if err == nil && strings.TrimSpace(previous) != fingerprint {
		err = quiet("write ssh.print " + fingerprint)
	}
	return signer, err
}

// sshState reports 0 for off, 1 for listening, 2 for enabled but not
// listening. An off/on pair between polls must also revoke old connections.
func sshState(report uintptr) uintptr {
	const controlSSH = 10
	state, _, errno := syscall.RawSyscall(sysControl, controlSSH, report, 0)
	if errno != 0 {
		return 0
	}
	return state
}

// Give each listener its own lifetime. On a failed Accept or an ordinary
// shutdown, release the child context before announcing that it stopped.
func startSSH(ctx context.Context, server sshd.Server, ln net.Listener) (<-chan error, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		err := server.Serve(ctx, ln)
		cancel()
		done <- err
	}()
	return done, cancel
}

func serveSSH(ctx context.Context, site *api.Service) {
	srv := sshd.Server{
		Files:   files.Control,
		Console: console.Remote{Run: runSSH, Resolve: resolveSSH, Show: showSSH, Send: sendSSH, Recover: func(err error) bool { return errors.Is(err, syscall.ESRCH) }},
		Authenticate: func(from netip.Addr, text string) bool {
			ok, _, _ := site.Authenticate(from, text, right)
			return ok
		},
	}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	var stop context.CancelFunc
	var done <-chan error
	var retry time.Time
	for {
		state := sshState(0)
		if done != nil && state != 1 {
			stop()
			<-done
			done, stop = nil, nil
			sshState(2)
		}
		if state != 0 && done == nil && time.Now().After(retry) {
			var err error
			srv.HostKey, err = hostKey()
			var ln net.Listener
			if err == nil {
				ln, err = net.Listen("tcp4", ":22")
			}
			if err != nil {
				fmt.Println("SSH:", err)
				retry = time.Now().Add(5 * time.Second)
			} else if sshState(1) == 0 {
				ln.Close()
				sshState(2)
			} else {
				done, stop = startSSH(ctx, srv, ln)
			}
		}
		select {
		case <-ctx.Done():
			if done != nil {
				<-done
			}
			return
		case err := <-done:
			done, stop = nil, nil
			sshState(2)
			if err != nil {
				fmt.Println("SSH:", err)
				retry = time.Now().Add(time.Second)
			}
		case <-tick.C:
		}
	}
}

func runSSH(ctx context.Context, line, dir string) (string, string, error) {
	if out, ok := networkCommand(ctx, line); ok {
		return string(out), dir, nil
	}
	return shellAt(line, dir)
}

func resolveSSH(id string) (console.Target, error) {
	list, err := guests()
	for _, g := range list {
		if strconv.Itoa(g.ID) == id || g.Name == id {
			return console.Target{ID: g.ID, Name: g.Name}, nil
		}
	}
	return console.Target{}, err
}

func consoleKey(t console.Target) []byte {
	if !t.Follow {
		return nil
	}
	key := make([]byte, 48)
	copy(key, t.Name)
	return key
}

func showSSH(ctx context.Context, t console.Target, out io.Writer) error {
	key := consoleKey(t)
	b := make([]byte, 16<<10)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var from uint64
	for {
		n, at, err := control(controlRead, uintptr(t.ID), key, uintptr(from), b)
		if err != nil {
			return err
		}
		if n > 0 {
			if _, err = out.Write(b[:n]); err != nil {
				return err
			}
		}
		if ^at <= 255 {
			return console.ExitStatus(^at)
		}
		from = max(from, at) + uint64(n)
		if n == len(b) {
			continue
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		}
	}
}

func sendSSH(ctx context.Context, t console.Target, b []byte) error {
	key := consoleKey(t)
	for len(b) > 0 {
		n, _, err := control(controlWrite, uintptr(t.ID), b, 0, key)
		if errors.Is(err, syscall.EAGAIN) {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-time.After(10 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}
