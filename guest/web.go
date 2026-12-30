//go:build ignore

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/password"
	"github.com/adrianliechti/capybara/internal/sshd"
	"github.com/adrianliechti/capybara/internal/status"
	"github.com/adrianliechti/capybara/internal/web"
)

// identity returns the key and certificate of the web console, and makes them
// the first time. Browsers remember the certificate, so it stays the same.
func identity() (tls.Certificate, error) {
	none := tls.Certificate{}
	read := func(name string) ([]byte, error) {
		text, err := shell("cat " + name)
		if err != nil || text == "error: file not found\n" {
			return nil, err
		}
		return base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	}
	save := func(name string, b []byte) error {
		return quiet("write " + name + " " + base64.StdEncoding.EncodeToString(b))
	}
	der, err := read(fs.WebKey)
	if err != nil {
		return none, errors.New("cannot read the key of the web console")
	}
	var key *ecdsa.PrivateKey
	if der == nil {
		if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return none, err
		}
		if der, err = x509.MarshalECPrivateKey(key); err != nil {
			return none, err
		}
		if err := save(fs.WebKey, der); err != nil {
			return none, err
		}
	} else if key, err = x509.ParseECPrivateKey(der); err != nil {
		return none, errors.New("cannot read the key of the web console")
	}
	old, err := read(fs.WebCert)
	if err != nil {
		old = nil
	}
	cert, err := web.Certificate(key, old, time.Now())
	if err != nil {
		return none, err
	}
	if string(cert) != string(old) {
		if err := save(fs.WebCert, cert); err != nil {
			return none, err
		}
	}
	print := web.Fingerprint(cert)
	if previous, err := shell("cat " + fs.WebPrint); err != nil || strings.TrimSpace(previous) != print {
		if err := quiet("write " + fs.WebPrint + " " + print); err != nil {
			return none, err
		}
	}
	return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}, nil
}

// The kernel owns the lifetime of this process too, see kernel/web.go.
func serveWeb() error {
	certificate, err := identity()
	if err != nil {
		return err
	}
	remote := console.Remote{Run: runSSH, Resolve: resolveSSH, Show: showSSH, Send: sendSSH,
		Recover: func(err error) bool { return errors.Is(err, syscall.ESRCH) }}
	source := status.Source{State: state, Files: files.Control}
	native := sshd.ShellControl(nativeShell)
	follow := func(ctx context.Context, target console.Target, in io.Reader, out io.Writer) error {
		go func() {
			b := make([]byte, 4<<10)
			for {
				n, err := in.Read(b)
				if n > 0 && sendSSH(ctx, target, b[:n]) != nil || err != nil {
					return
				}
			}
		}()
		err := showSSH(ctx, target, out)
		if errors.Is(err, syscall.ESRCH) {
			return nil // it ended
		}
		return err
	}
	srv := web.New(web.System{
		Password: right,
		Live:     source.Live,
		Run: func(line string) (string, error) {
			out, _, err := shellAt(line, "/")
			return out, err
		},
		Attach: func(ctx context.Context, name string, in io.Reader, out io.Writer) error {
			target, err := resolveSSH(name)
			if err != nil {
				return err
			}
			if target.ID == 0 {
				return errors.New("it does not run any more")
			}
			return follow(ctx, target, in, out)
		},
		Enter: func(ctx context.Context, name string, in io.Reader, out io.Writer) error {
			text, _, err := shellAt("timmy exec -it "+name+" sh", "/")
			var slot int
			if _, scan := fmt.Sscanf(text, "Started process %d", &slot); err != nil || scan != nil {
				return errors.New(strings.TrimSpace(text))
			}
			// The reply names the process too, "Started process 6 (timmy-68)."
			_, tail, _ := strings.Cut(text, " (")
			own, _, ok := strings.Cut(tail, ").")
			if !ok {
				return errors.New(strings.TrimSpace(text))
			}
			// Nobody can come back to this shell, so it ends with the page.
			defer func() {
				if target, err := resolveSSH(own); err == nil && target.ID == slot {
					shell("kill " + own)
				}
			}()
			return follow(ctx, console.Target{Name: own, ID: slot, Follow: true}, in, out)
		},
		Shell: func(ctx context.Context, size sshd.Window, changes <-chan sshd.Window, in io.Reader, out io.Writer) error {
			err := native.Terminal(ctx, "", size, changes, in, out)
			if errors.Is(err, syscall.ENOSYS) {
				return remote.Shell(ctx, in, out, true)
			}
			return err
		},
		SetPassword: func(text string) error {
			record, err := password.Record(text)
			if err != nil {
				return err
			}
			if err := quiet("write " + password.File + " " + record); err != nil {
				return err
			}
			return quiet("ssh reload")
		},
		Update:  func() (any, error) { return readVersions() },
		Storage: source.Storage,
		Files:   files.Control,
		Volumes: sshd.Volumes{Stage: stageVolume, Publish: publishVolume, Open: openVolume},
	})
	ln, err := net.Listen("tcp4", ":8443")
	if err != nil {
		return err
	}
	return srv.Serve(ln, certificate)
}
