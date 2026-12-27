//go:build integration

package test

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// pin the host key shown at the machine, including across updates.
type sshHost struct {
	t                    *testing.T
	address, fingerprint string
	*ssh.Client
}

func newHost(t *testing.T, port int) *sshHost {
	h := &sshHost{t: t, address: fmt.Sprintf("127.0.0.1:%d", port)}
	t.Cleanup(h.disconnect)
	return h
}

func (h *sshHost) disconnect() {
	if h.Client != nil {
		h.Close()
		h.Client = nil
	}
}

func (h *sshHost) dial(print, password string) (*ssh.Client, error) {
	return h.dialUser("root", print, password)
}

func (h *sshHost) dialUser(user, print, password string) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != print {
				return fmt.Errorf("unexpected SSH host key %s", ssh.FingerprintSHA256(key))
			}
			return nil
		},
	}
	raw, err := net.DialTimeout("tcp4", h.address, 3*time.Second)
	if err != nil {
		return nil, err
	}
	raw.SetDeadline(time.Now().Add(30 * time.Second))
	conn, ch, reqs, err := ssh.NewClientConn(raw, h.address, cfg)
	if err != nil {
		raw.Close()
		return nil, err
	}
	raw.SetDeadline(time.Time{})
	return ssh.NewClient(conn, ch, reqs), nil
}

func (h *sshHost) login(print string) {
	h.t.Helper()
	if print == "" || h.fingerprint != "" && h.fingerprint != print {
		h.t.Fatalf("SSH fingerprint %q, previously %q", print, h.fingerprint)
	}
	h.disconnect()
	c, err := h.dial(print, secret)
	if err != nil {
		h.t.Fatal(err)
	}
	h.fingerprint, h.Client = print, c
}

func (h *sshHost) exec(line string, in io.Reader, out io.Writer) error {
	s, err := h.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	var stderr strings.Builder
	s.Stdin, s.Stdout, s.Stderr = in, out, &stderr
	if line == "" {
		if err = s.Shell(); err == nil {
			err = s.Wait()
		}
	} else {
		err = s.Run(line)
	}
	if err != nil && stderr.Len() > 0 {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return err
}

func (h *sshHost) command(line, stdin string) (string, error) {
	var out bytes.Buffer
	err := h.exec(line, strings.NewReader(stdin), &out)
	return strings.ReplaceAll(out.String(), "\r", ""), err
}

func (h *sshHost) run(line string) string {
	h.t.Helper()
	out, err := h.command(line, "")
	if err != nil {
		h.t.Fatalf("ssh %q: %v: %s", line, err, out)
	}
	return out
}

func (h *sshHost) transfer() *sftp.Client {
	h.t.Helper()
	c, err := sftp.NewClient(h.Client)
	if err != nil {
		h.t.Fatal(err)
	}
	return c
}

// put uses the common editor pattern of renaming only after successful close.
func (h *sshHost) put(name string, src io.Reader) {
	h.t.Helper()
	c := h.transfer()
	defer c.Close()
	f, err := c.OpenFile(name+".part", os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		h.t.Fatal(err)
	}
	_, err = io.Copy(f, src)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = c.PosixRename(name+".part", name)
	}
	if err != nil {
		h.t.Fatalf("sftp put %s: %v", name, err)
	}
}
