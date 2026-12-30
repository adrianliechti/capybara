//go:build ignore

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/sshd"
	"golang.org/x/crypto/ssh"
)

func hostKey() (ssh.Signer, error) {
	text, err := shell("cat " + fs.SSHKey)
	if err != nil {
		return nil, err
	}
	var key ed25519.PrivateKey
	if text == "error: file not found\n" {
		_, key, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if err = quiet("write " + fs.SSHKey + " " + base64.StdEncoding.EncodeToString(key.Seed())); err != nil {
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
	previous, err := shell("cat " + fs.SSHPrint)
	if err == nil && strings.TrimSpace(previous) != fingerprint {
		err = quiet("write " + fs.SSHPrint + " " + fingerprint)
	}
	return signer, err
}

// An older installation without an explicit SSH setting may use its
// existing password. Only adopt key files after the migration is complete.
func loginKeys() []byte {
	mode, err := shell("cat " + fs.SSHMode)
	if err != nil || strings.TrimSpace(mode) != "on" {
		return nil
	}
	data, err := files.FS(files.Control).ReadFile("/.ssh/authorized_keys", 64<<10)
	if err != nil {
		return nil
	}
	return data
}

// The kernel owns the service lifetime. It starts this process only when
// SSH is enabled and ends it (including every session) on ssh off.
func serve() error {
	key, err := hostKey()
	if err != nil {
		return err
	}
	srv := sshd.Server{
		HostKey:        key,
		Native:         nativeShell,
		Password:       right,
		AuthorizedKeys: loginKeys,
		Files:          files.Control,
		Volumes:        &sshd.Volumes{Stage: stageVolume, Publish: publishVolume, Open: openVolume},
		Console: console.Remote{Run: runSSH, Resolve: resolveSSH, Show: showSSH, Send: sendSSH,
			Recover: func(err error) bool { return errors.Is(err, syscall.ESRCH) }},
	}
	if info, err := overview(); err == nil && info.Build != "" {
		srv.Overview = overview
	}
	ln, err := net.Listen("tcp4", ":22")
	if err != nil {
		return err
	}
	return srv.Serve(context.Background(), ln)
}

func overview() (sshd.Overview, error) {
	var info sshd.Overview
	b, err := state(0)
	if err == nil {
		err = json.Unmarshal(b, &info)
	}
	return info, err
}

func runSSH(ctx context.Context, line, dir string) (string, string, error) {
	if out, ok, err := inspect(line); ok {
		return out, dir, err
	}
	if out, ok, err := networkCommand(ctx, line); ok {
		return out, dir, err
	}
	return shellAt(line, dir)
}

func resolveSSH(id string) (console.Target, error) {
	slot, pid, err := control(controlResolve, 0, []byte(id), 0, nil)
	return console.Target{ID: slot, PID: pid}, err
}

func consoleKey(t console.Target) (uintptr, []byte) {
	if !t.Follow || t.PID != 0 {
		return uintptr(t.PID), nil
	}
	key := make([]byte, 48)
	copy(key, t.Name)
	return uintptr(t.ID), key
}

func showSSH(ctx context.Context, t console.Target, out io.Writer) error {
	return showGuest(ctx, t, out, out)
}

func showGuest(ctx context.Context, t console.Target, out, diagnostics io.Writer) error {
	id, key := consoleKey(t)
	b := make([]byte, 16<<10)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var from uint64
	for {
		n, at, err := control(controlRead, id, key, uintptr(from), b)
		if err != nil {
			return err
		}
		if n > 0 {
			w := out
			// The host launcher's stream is PID-bound. The top bit
			// distinguishes diagnostics from guest console output.
			if t.Follow && t.PID != 0 && at>>63 != 0 {
				at &^= 1 << 63
				w = diagnostics
			}
			if _, err = w.Write(b[:n]); err != nil {
				return err
			}
		}
		if ^at <= 255 {
			return console.ExitStatus(^at)
		}
		from = max(from, at) + uint64(n)
		if n > 0 {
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
	id, key := consoleKey(t)
	for len(b) > 0 {
		n, _, err := control(controlWrite, id, b, 0, key)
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

func nativeShell(op, pid, flags uintptr, data []byte) (int, uint64, error) {
	const controlShell = 12
	n, other, errno := syscall.RawSyscall6(sysControl, controlShell, op, pid, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)), flags)
	runtime.KeepAlive(data)
	if errno != 0 {
		return 0, 0, errno
	}
	return int(n), uint64(other), nil
}
