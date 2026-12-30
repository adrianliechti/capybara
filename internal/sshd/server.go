// Package sshd serves the Capybara shell, file transfers and access to
// published loopback ports. There is no local operating system shell.
package sshd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/shell"
	"golang.org/x/crypto/ssh"
)

type Server struct {
	HostKey        ssh.Signer
	Password       func(string) bool
	AuthorizedKeys func() []byte
	Console        console.Remote
	Native         ShellControl
	Overview       func() (Overview, error)
	Files          files.FS
	Volumes        *Volumes
}

const (
	consoleUser      = "console"
	maxConnections   = 8
	maxChannels      = 16
	handshakeTimeout = 20 * time.Second
)

// Serve owns the listener and closes every channel on shutdown, including
// idle sessions, unfinished handshakes and forwarded connections.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	var attempts Guesses
	// The console alias selects a terminal, using the same credentials
	// and the same per-address throttle as a regular root login.
	login := func(user string) bool {
		return user == shell.SSHUser || user == consoleUser && s.Overview != nil && s.Native != nil
	}
	config := &ssh.ServerConfig{
		MaxAuthTries:  3,
		ServerVersion: "SSH-2.0-Capybara",
		PasswordCallback: func(c ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
			from, err := netip.ParseAddrPort(c.RemoteAddr().String())
			if err != nil || !login(c.User()) || !attempts.Allow(from.Addr(), time.Now(), func() bool { return s.Password(string(password)) }) {
				return nil, errors.New("login failed")
			}
			return nil, nil
		},
	}
	if s.AuthorizedKeys != nil {
		config.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if login(c.User()) && authorized(s.AuthorizedKeys(), key) {
				return nil, nil
			}
			return nil, errors.New("login failed")
		}
	}
	config.AddHostKey(s.HostKey)
	ctx, cancel := context.WithCancel(ctx)
	context.AfterFunc(ctx, func() { ln.Close() })
	slots := make(chan struct{}, maxConnections)
	channels := make(chan struct{}, maxChannels)
	var active sync.WaitGroup
	defer active.Wait()
	defer cancel()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case slots <- struct{}{}:
			active.Go(func() {
				defer func() { <-slots }()
				s.connection(ctx, c, config, channels, true)
			})
		default:
			c.Close()
		}
	}
}

func (s *Server) connection(ctx context.Context, raw net.Conn, config *ssh.ServerConfig, slots chan struct{}, ports bool) {
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	defer stop()
	raw.SetDeadline(time.Now().Add(handshakeTimeout))
	conn, in, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	defer conn.Close()
	raw.SetDeadline(time.Time{})
	go ssh.DiscardRequests(requests)
	ctx, cancel := context.WithCancel(ctx)
	var active sync.WaitGroup
	defer active.Wait()
	defer cancel()
	panel := conn.User() == consoleUser
	for ch := range in {
		if ch.ChannelType() != "session" && (panel || !ports || ch.ChannelType() != "direct-tcpip") {
			ch.Reject(ssh.UnknownChannelType, "unsupported channel")
			continue
		}
		select {
		case slots <- struct{}{}:
			active.Go(func() {
				defer func() { <-slots }()
				if ch.ChannelType() == "direct-tcpip" {
					forward(ctx, ch)
				} else {
					s.session(ctx, ch, panel)
				}
			})
		default:
			ch.Reject(ssh.ResourceShortage, "too many channels")
		}
	}
}

func (s *Server) session(ctx context.Context, request ssh.NewChannel, panel bool) {
	ch, reqs, err := request.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	tty := false
	var initial window
	changes := make(chan window, 1)
	resize := func(r *ssh.Request) bool {
		var w window
		if !tty || ssh.Unmarshal(r.Payload, &w) != nil {
			return false
		}
		select {
		case <-changes:
		default:
		}
		changes <- w
		return true
	}
	for r := range reqs {
		var arg struct{ Text string }
		var run func(context.Context) error
		switch r.Type {
		case "pty-req":
			var pty struct {
				Term                         string
				Columns, Rows, Width, Height uint32
				Modes                        string
			}
			ok := !tty && ssh.Unmarshal(r.Payload, &pty) == nil
			if ok {
				initial = window{pty.Columns, pty.Rows, pty.Width, pty.Height}
			}
			tty = tty || ok
			r.Reply(ok, nil)
			continue
		case "window-change":
			r.Reply(resize(r), nil)
			continue
		case "shell":
			if panel && len(r.Payload) == 0 {
				run = func(ctx context.Context) error {
					if !tty {
						return errors.New("console needs an interactive terminal. Use root for commands and scripts")
					}
					return s.overview(ctx, ch, initial, changes)
				}
			} else if len(r.Payload) == 0 {
				run = func(ctx context.Context) error { return s.shell(ctx, ch, tty, initial, changes, nil) }
			}
		case "exec":
			if !panel && ssh.Unmarshal(r.Payload, &arg) == nil {
				run = func(ctx context.Context) error {
					if s.Volumes != nil && console.ValidLine(arg.Text) {
						if handled, err := s.Volumes.stream(ctx, arg.Text, tty, ch, ch); handled {
							return err
						}
					}
					return s.shell(ctx, ch, tty, initial, changes, &arg.Text)
				}
			}
		case "subsystem":
			if !panel && s.Files != nil && !tty && ssh.Unmarshal(r.Payload, &arg) == nil && arg.Text == "sftp" {
				run = func(context.Context) error { return (transfer{s.Files}).serve(ch) }
			}
		}
		if run == nil {
			r.Reply(false, nil)
			continue
		}
		r.Reply(true, nil)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() {
			defer cancel()
			for next := range reqs {
				next.Reply(next.Type == "window-change" && resize(next), nil)
			}
		}()
		var status struct{ Code uint32 }
		if err := run(ctx); err != nil {
			status.Code = 1
			var result console.ExitStatus
			if errors.As(err, &result) {
				status.Code = uint32(result)
			} else if !errors.Is(err, console.ErrCommand) && !errors.Is(err, context.Canceled) {
				fmt.Fprintln(ch.Stderr(), err)
			}
		}
		ch.SendRequest("exit-status", false, ssh.Marshal(status))
		return
	}
}

// The only possible destination is a numeric loopback endpoint. The kernel
// additionally requires an explicit TCP publication from a running guest.
func forward(ctx context.Context, req ssh.NewChannel) {
	var addr struct {
		Host       string
		Port       uint32
		Origin     string
		OriginPort uint32
	}
	if ssh.Unmarshal(req.ExtraData(), &addr) != nil || addr.Port == 0 || addr.Port > 65535 ||
		(addr.Host != "127.0.0.1" && addr.Host != "localhost" && addr.Host != "::1") {
		req.Reject(ssh.Prohibited, "only published local TCP ports are available")
		return
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	to, err := d.DialContext(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(int(addr.Port)))
	if err != nil {
		req.Reject(ssh.ConnectionFailed, "port unavailable")
		return
	}
	defer to.Close()
	from, requests, err := req.Accept()
	if err != nil {
		return
	}
	defer from.Close()
	go ssh.DiscardRequests(requests)
	stop := context.AfterFunc(ctx, func() { to.Close() })
	defer stop()
	go func() {
		io.Copy(to, from)
		to.(*net.TCPConn).CloseWrite()
	}()
	io.Copy(from, to)
	from.CloseWrite()
}
