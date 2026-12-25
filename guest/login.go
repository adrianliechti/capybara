//go:build ignore

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	settings "github.com/adrianliechti/capybara/internal/guest"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func init() { login = registryLogin }

// Login is local to the Capybara host. Store only a verified credential
// for an exact registry, and forget it at logout or reboot.
func registryControl(op uintptr, server string, data []byte) (int, error) {
	const controlRegistry = 9
	host := []byte(server)
	n, _, errno := syscall.RawSyscall6(sysControl, controlRegistry, op, uintptr(unsafe.Pointer(unsafe.SliceData(host))), uintptr(len(host)), uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)))
	runtime.KeepAlive(host)
	runtime.KeepAlive(data)
	if errno != 0 {
		return 0, errno
	}
	return int(n), nil
}

func registryName(src string) (name.Registry, error) {
	server := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(src), "https://"), "/")
	switch server {
	case "", "docker.io", "index.docker.io/v1", "registry-1.docker.io":
		server = name.DefaultRegistry
	}
	if strings.ContainsAny(server, "/?#@\\") {
		return name.Registry{}, errors.New("expected a registry host, optionally with a port")
	}
	return name.NewRegistry(server, name.StrictValidation)
}

// The registry package also supports anonymous HTTP on private networks.
// Authenticated requests, including token requests, must always use TLS.
type registryTLS struct{}

func (registryTLS) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" {
		return nil, errors.New("registry credentials require HTTPS")
	}
	return remote.DefaultTransport.RoundTrip(r)
}

func registryOptions(reg name.Registry) ([]remote.Option, error) {
	key, err := registryName(reg.RegistryStr())
	if err != nil {
		return nil, err
	}
	var data [settings.MaxCredential]byte
	defer clear(data[:])
	n, err := registryControl(settings.AuthRead, key.RegistryStr(), data[:])
	// Standalone imported launchers have no access to the host keyring.
	if errors.Is(err, syscall.ENOSYS) {
		return nil, nil
	}
	if err != nil || n == 0 {
		return nil, err
	}
	user, password, ok := bytes.Cut(data[:n], []byte{0})
	if !ok {
		return nil, errors.New("invalid registry credential")
	}
	auth := &authn.Basic{Username: string(user), Password: string(password)}
	return []remote.Option{remote.WithTransport(registryTLS{}), remote.WithAuth(auth)}, nil
}

func loginLine(r *bufio.Reader, echo bool) ([]byte, error) {
	var value []byte
	for {
		b, err := r.ReadByte()
		switch {
		case err == io.EOF && len(value) > 0:
			return value, nil
		case err != nil:
			return nil, err
		case b == '\r' || b == '\n':
			return value, nil
		case b == 3 || b == 4:
			return nil, errors.New("login canceled")
		case b == 8 || b == 127:
			if len(value) > 0 {
				value = value[:len(value)-1]
				if echo {
					fmt.Print("\b \b")
				}
			}
		case b < 32:
			return nil, errors.New("invalid input")
		case len(value) >= settings.MaxCredential:
			return nil, errors.New("credential is too long")
		default:
			value = append(value, b)
			if echo {
				os.Stdout.Write([]byte{b})
			}
		}
	}
}

func registryLogin(cmd settings.Login) error {
	reg, err := registryName(string(cmd.Server))
	if err != nil {
		return err
	}
	server := reg.RegistryStr()
	if string(cmd.Action) == "logout" {
		if _, err := registryControl(settings.AuthDelete, server, nil); err != nil {
			return err
		}
		fmt.Println("Logged out of", server)
		return nil
	}
	reader := bufio.NewReader(os.Stdin)
	user := cmd.User
	if len(user) == 0 {
		fmt.Print("Username: ")
		user, err = loginLine(reader, true)
		fmt.Println()
		if err != nil {
			return err
		}
	}
	if len(user) == 0 || bytes.ContainsAny(user, ":\x00\r\n") {
		return errors.New("invalid registry username")
	}
	if !cmd.Stdin {
		fmt.Print("Password or access token: ")
	}
	pw, err := loginLine(reader, false)
	if !cmd.Stdin {
		fmt.Println()
	}
	if err != nil {
		return err
	}
	defer clear(pw)
	if len(pw) == 0 || len(user)+len(pw)+1 > settings.MaxCredential {
		return errors.New("empty or oversized registry credential")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	auth := &authn.Basic{Username: string(user), Password: string(pw)}
	rt, err := transport.NewWithContext(ctx, reg, auth, registryTLS{}, nil)
	if err != nil {
		return fmt.Errorf("login to %s: %w", server, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+server+"/v2/", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return fmt.Errorf("login to %s: %w", server, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("login to %s: %s", server, resp.Status)
	}
	data := make([]byte, len(user)+1+len(pw))
	defer clear(data)
	copy(data, user)
	copy(data[len(user)+1:], pw)
	if _, err = registryControl(settings.AuthWrite, server, data); err != nil {
		return err
	}
	fmt.Printf("Login succeeded for %s until logout or reboot.\n", server)
	return nil
}
