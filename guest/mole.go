//go:build ignore

package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/mole"
	"github.com/adrianliechti/capybara/internal/sshd"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// See kernel/mole.go. The kernel shows the last line that does not start with a
// space as the state of the connection.
const (
	moleJoin = fs.MoleJoin
	moleGone = 2
)

// errMole ends the program for good. The kernel does not start it again.
var errMole = errors.New("")

func moleDial(ctx context.Context, _, address string) (net.Conn, error) {
	return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp4", address)
}

func saveMole(name, line string) error { return quiet("write " + name + " " + line) }

func removeMole(name string) error {
	out, err := shell("rm " + name)
	if err == nil && out != "" && out != "error: file not found\n" {
		err = errors.New(strings.TrimSpace(out))
	}
	return err
}

// serveMole runs while the machine is enrolled, or has a token to do that.
func serveMole() error {
	info, err := moleClock()
	if err != nil {
		return err
	}
	var lines [len(mole.Files)]string
	for i, name := range mole.Files {
		if lines[i], err = saved(name); err != nil {
			return err
		}
	}
	var id *mole.Identity
	if lines[0] == "" {
		if id, err = joinMole(); err != nil {
			return err
		}
	} else {
		if err := removeMole(moleJoin); err != nil {
			return err
		}
		if id, err = mole.Parse(lines); err != nil {
			fmt.Printf("Mole cannot start: %v.\n", err)
			return errMole
		}
	}
	remote := console.Remote{Run: runSSH, Resolve: resolveSSH, Show: showSSH, Send: sendSSH,
		Recover: func(err error) bool { return errors.Is(err, syscall.ESRCH) }}
	volumes := &sshd.Volumes{Stage: stageVolume, Publish: publishVolume, Open: openVolume}
	agent := mole.Agent{
		Identity: id,
		Dial:     moleDial,
		Name:     info.name,
		Version:  "capybara",
		Facts:    info.facts,
		Save: func(id *mole.Identity) error {
			lines, err := id.Lines()
			if err != nil {
				return err
			}
			last := len(lines) - 1 // only the certificate changes
			return saveMole(mole.Files[last], lines[last])
		},
		Serve: func(ctx context.Context, c net.Conn, host ssh.Signer, user string, key ssh.PublicKey) {
			srv := sshd.Server{HostKey: host, Native: nativeShell, Files: files.Control, Volumes: volumes, Console: remote}
			srv.Relay(ctx, c, user, key)
		},
		Ports: func() ([]mole.Port, error) {
			list, err := saved(fs.MolePorts)
			if err != nil {
				return nil, err
			}
			return mole.ParsePorts(list)
		},
		// The kernel connects only to TCP ports that a workload publishes.
		Open: func(ctx context.Context, port int) (net.Conn, error) {
			return moleDial(ctx, "tcp4", fmt.Sprint("127.0.0.1:", port))
		},
		Status: func(text string) { fmt.Println(text) },
		Audit:  func(text string) { fmt.Println(" " + time.Now().UTC().Format(time.DateTime) + "  " + text) },
	}
	err = agent.Run(context.Background())
	switch {
	case errors.Is(err, mole.ErrUnenrolled):
		fmt.Println("The controller has unenrolled this machine.")
		_, err = shell("mole leave") // which ends this program
		return err
	case errors.Is(err, mole.ErrExpired):
		fmt.Println("The machine was offline for more than a week, so its enrollment has expired.")
		return errMole
	}
	return err
}

// joinMole uses the token. A wrong answer ends it, and so does no answer for
// some time. In both cases the file goes, and the last line tells why.
func joinMole() (*mole.Identity, error) {
	text, err := saved(moleJoin)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*mole.Identity, error) {
		if e := removeMole(moleJoin); e != nil {
			return nil, e
		}
		fmt.Printf("Joining Mole failed: %v.\n", err)
		return nil, errMole
	}
	args := strings.Fields(text)
	if len(args) < 2 {
		return fail(errors.New("no token"))
	}
	var ca []byte
	var roots *x509.CertPool
	if len(args) > 2 {
		if ca, err = files.FS(files.Control).ReadFile(args[2], 64<<10); err != nil {
			return fail(fmt.Errorf("cannot read %s: %w", args[2], err))
		}
	} else {
		pem, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
		roots = x509.NewCertPool()
		if err != nil || !roots.AppendCertsFromPEM(pem) {
			return fail(errors.New("missing root certificates"))
		}
	}
	fmt.Println("Joining " + args[0] + ".")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for {
		id, err := mole.Join(ctx, moleDial, roots, args[0], args[1], ca)
		if err == nil {
			if err = keepMole(id); err != nil {
				return fail(err)
			}
			return id, nil
		}
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) && len(ca) == 0 {
			return fail(errors.New("no public authority has signed the server's certificate. Name the CA file of the controller"))
		}
		var network net.Error
		if !errors.As(err, &network) || ctx.Err() != nil {
			return fail(err)
		}
		select {
		case <-ctx.Done():
			return fail(err)
		case <-time.After(3 * time.Second):
		}
	}
}

// keepMole writes the file that completes the enrollment last.
func keepMole(id *mole.Identity) error {
	lines, err := id.Lines()
	if err != nil {
		return err
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if err := saveMole(mole.Files[i], lines[i]); err != nil {
			return err
		}
	}
	return removeMole(moleJoin)
}

type moleInfo struct {
	name  string
	facts any
}

// moleClock waits until the machine knows the time. Certificates and the end of
// each access depend on it.
func moleClock() (moleInfo, error) {
	var m struct {
		Name   string
		Arch   string
		Build  string `json:"host_build"`
		Memory int64
		CPUs   int
		Uptime int64
		Clock  struct {
			Guessed bool
			Server  string
		}
	}
	for said := false; ; time.Sleep(time.Second) {
		b, err := state(0)
		if err == nil {
			err = json.Unmarshal(b, &m)
		}
		if err != nil {
			return moleInfo{}, err
		}
		if !m.Clock.Guessed {
			break
		}
		if !said {
			fmt.Println("Mole waits until a time server has set the clock. See date.")
			said = true
		}
	}
	name, err := saved(fs.HostnameFile)
	if err != nil {
		return moleInfo{}, err
	}
	if name == "" {
		name = "capybara"
	}
	type object = map[string]any
	now := time.Now().UTC()
	return moleInfo{name, object{
		"system": object{
			"os":   object{"id": "capybara", "name": "Capybara OS", "version": m.Build},
			"arch": m.Arch, "fqdn": name, "time_zone": "UTC",
			"booted_at": now.Add(-time.Duration(m.Uptime) * time.Second),
		},
		"hardware":     object{"model": m.Name, "memory_mib": m.Memory >> 20},
		"health":       object{},
		"collected_at": now,
	}}, nil
}

const moleHelp = `Usage: system mole                          show the connection
       system mole join [--ca FILE] SERVER   enroll with a token
       system mole ports [PORT[=NAME]...]    show or set the ports for tunnels
       system mole ports off                 offer no ports
       system mole leave                     end access through Mole

SERVER is the address of the Mole console, like https://mole.example.com.
Create an enrollment for Linux there first. The command asks for its token, or
reads it from a pipe. With --ca, SERVER is the address for agents instead, and
FILE has the controller's ca.pem.

Tunnels lead to TCP ports that a workload publishes, also only on 127.0.0.1. For
example: system mole ports 8080=Shop 5432=Database
`

// systemMole asks for the token, so that it is not on a command line, and waits
// for the result.
func systemMole(args []string) error {
	if len(args) != 0 && args[0] == "ports" {
		line := strings.TrimSpace("mole ports " + strings.Join(args[1:], ","))
		if !validSystem(line) {
			return errors.New("usage: system mole ports [PORT[=NAME]...] or system mole ports off")
		}
		return systemLine(line)
	}
	if len(args) == 0 || args[0] != "join" {
		if len(args) == 1 && args[0] == "leave" || len(args) == 0 {
			return systemLine(strings.TrimSpace("mole " + strings.Join(args, " ")))
		}
		fmt.Print(moleHelp)
		if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
			return nil
		}
		return console.ErrCommand
	}
	args = args[1:]
	ca := ""
	if len(args) == 3 && args[0] == "--ca" {
		path, err := filepath.Abs(args[1])
		if err != nil {
			return err
		}
		if strings.ContainsAny(path, " \t\r\n") {
			return errors.New("the path of the CA file must not have spaces")
		}
		if _, err := os.Stat(path); err != nil {
			return err
		}
		ca, args = " "+path, args[2:]
	}
	if len(args) != 1 || !strings.HasPrefix(args[0], "https://") || strings.ContainsAny(args[0], " \t\r\n") {
		return errors.New(strings.TrimSpace(moleHelp))
	}
	// It is long, works once and only for minutes, so show what was pasted.
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Token: ")
	}
	token, err := bufio.NewReader(io.LimitReader(os.Stdin, 1<<10)).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	token = strings.TrimSpace(token)
	if len(token) != 64 || strings.Trim(token, "0123456789abcdef") != "" {
		return errors.New("that is not a token. It has 64 letters and digits")
	}
	out, _, err := shellAt("mole join "+args[0]+" "+token+ca, "/")
	for end := time.Now().Add(90 * time.Second); err == nil && time.Now().Before(end); out, _, err = shellAt("mole", "/") {
		if strings.HasPrefix(out, "Connected ") {
			fmt.Print(out)
			return nil
		}
		if strings.Contains(out, "This machine is not in Mole.") || strings.Contains(out, "Use mole leave") {
			err = console.ErrCommand
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	out = strings.TrimSpace(systemHints.Replace(out))
	if err == nil {
		return errors.New("Not connected yet. " + out)
	}
	if out != "" {
		return errors.New(out)
	}
	return err
}
