//go:build ignore

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/cloud"
	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/password"
)

const (
	cloudKeys = "/.ssh/authorized_keys"
	cloudWait = time.Minute // SSH starts afterwards in any case
)

// saved returns what a file of the machine has, or nothing.
func saved(name string) (string, error) {
	text, err := shell("cat " + name)
	if text == "error: file not found\n" {
		return "", nil
	}
	if err == nil && strings.HasPrefix(text, "error: ") {
		err = errors.New(strings.TrimSpace(text))
	}
	return strings.TrimSpace(text), err
}

// joinCloud sets up a server at its first start. The kernel runs it before SSH,
// and not again once cloud.id has the serial number of the server.
func joinCloud() error {
	b, err := state(0)
	if err != nil {
		return err
	}
	var machine struct{ Firmware cloud.Hardware }
	if err := json.Unmarshal(b, &machine); err != nil {
		return err
	}
	here := machine.Firmware
	if !cloud.Known(here) || here.Serial == "" {
		return nil
	}
	last, err := saved(fs.CloudFile)
	if err != nil {
		return err
	}
	record, err := saved(password.File)
	if err != nil {
		return err
	}
	disk := files.FS(files.Control)
	keys, err := disk.ReadFile(cloudKeys, 64<<10)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	step := cloud.Next(here.Serial, last, record != "" || len(keys) != 0)
	switch step {
	case cloud.Nothing:
		return nil
	case cloud.Remember:
		fmt.Fprintln(os.Stdout, "This machine has a password or keys already. They stay as they are.")
		return quiet("write " + fs.CloudFile + " " + here.Serial)
	case cloud.Renew:
		// The disk is a copy. The services make new keys when they start.
		for _, name := range []string{
			fs.SSHKey, fs.SSHPrint, fs.WebKey, fs.WebCert, fs.WebPrint,
			fs.MoleConf, fs.MoleCA, fs.MoleKey, fs.MoleCert, fs.MoleJoin, fs.MolePorts,
		} {
			if out, err := shell("rm " + name); err != nil || out != "" && out != "error: file not found\n" {
				return fmt.Errorf("cannot replace %s: %s", name, strings.TrimSpace(out))
			}
		}
	}
	in, err := askCloud(here)
	if err != nil {
		return err
	}
	if len(in.Keys) != 0 {
		if _, err := disk.Stat("/.ssh"); errors.Is(err, os.ErrNotExist) {
			if err := quiet("mkdir /.ssh"); err != nil {
				return err
			}
		}
		if err := disk.Update(cloudKeys, cloud.Merge(keys, in.Keys), false); err != nil {
			return err
		}
		if err := quiet("write " + fs.SSHMode + " on"); err != nil {
			return err
		}
	}
	if in.Name != "" {
		if err := quiet("write " + fs.HostnameFile + " " + in.Name); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stdout, "%s: server %s, name %q, %d SSH keys\n", here.Vendor, in.ID, in.Name, len(in.Keys))
	return quiet("write " + fs.CloudFile + " " + in.ID)
}

// askCloud waits for a service that may start later than the server.
func askCloud(here cloud.Hardware) (*cloud.Instance, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cloudWait)
	defer cancel()
	get := cloud.HTTP(&http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		},
	}})
	for {
		in, err := cloud.Read(ctx, get, here)
		if err == nil {
			return in, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(2 * time.Second):
		}
	}
}
