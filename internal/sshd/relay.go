package sshd

import (
	"bytes"
	"context"
	"errors"
	"net"

	"golang.org/x/crypto/ssh"
)

// Relay serves one connection that somebody else has authorized, to a single
// user with a single key. The password and the saved keys do not open it. It
// has sessions and SFTP, but no way to other ports. It ends with the context.
func (s *Server) Relay(ctx context.Context, c net.Conn, user string, key ssh.PublicKey) {
	config := &ssh.ServerConfig{
		MaxAuthTries:  3,
		ServerVersion: "SSH-2.0-Capybara",
		PublicKeyCallback: func(m ssh.ConnMetadata, offered ssh.PublicKey) (*ssh.Permissions, error) {
			if m.User() != user || !bytes.Equal(offered.Marshal(), key.Marshal()) {
				return nil, errors.New("login failed")
			}
			return nil, nil
		},
	}
	config.AddHostKey(s.HostKey)
	s.connection(ctx, c, config, make(chan struct{}, maxChannels), false)
}
