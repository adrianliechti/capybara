package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/console"
	"github.com/adrianliechti/capybara/internal/shell"
)

func (c *client) remote() console.Remote {
	return console.Remote{
		Run: c.post, Resolve: c.resolve, Show: c.show,
		Send: func(ctx context.Context, t console.Target, b []byte) error {
			_, err := c.textContext(ctx, "POST", consolePath(t), string(b))
			return err
		},
		Recover: func(err error) bool { var no refused; return errors.As(err, &no) },
	}
}

func consolePath(t console.Target) string {
	name, id, follow := t.Name, t.ID, t.Follow
	path := "/v1/guests/" + url.PathEscape(name) + "/console?"
	if id != 0 {
		path += "id=" + strconv.Itoa(id) + "&"
	}
	if follow {
		path += "follow=1&"
	}
	return path
}

func (c *client) show(ctx context.Context, t console.Target, out io.Writer) error {
	path := consolePath(t)
	for next := "0"; ; {
		req, err := http.NewRequestWithContext(ctx, "GET", c.base+path+"from="+next, nil)
		if err != nil {
			return err
		}
		resp, err := c.send(req)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		next = resp.Header.Get("Next")
		if next == "end" {
			status, _ := strconv.ParseUint(resp.Header.Get("X-Capybara-Status"), 10, 8)
			return console.ExitStatus(status)
		}
	}
}

func (c *client) post(ctx context.Context, line, dir string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	path := "/v1/command"
	if dir != "" && dir != shell.Home {
		path += "?cwd=" + url.QueryEscape(dir)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+path, strings.NewReader(line))
	if err != nil {
		return "", dir, err
	}
	resp, err := c.send(req)
	if err != nil {
		return "", dir, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err == nil && resp.Header.Get("X-Capybara-Status") == "1" {
		err = console.ErrCommand
	}
	return string(b), resp.Header.Get("X-Capybara-Cwd"), err
}

func (c *client) resolve(id string) (console.Target, error) {
	list, err := c.list()
	for _, g := range list {
		if g.ID != 0 && (strconv.Itoa(g.ID) == id || g.Name == id) {
			return console.Target{ID: g.ID, Name: g.Name}, nil
		}
	}
	return console.Target{}, err
}

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...)
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// terminal opens the host shell, attaches to a guest or runs one command.
func (c *client) terminal(name []string, line string) error {
	state, err := stty("-g")
	raw := err == nil
	if raw {
		if _, err := stty("raw", "-echo"); err != nil {
			return err
		}
		defer stty(state)
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, syscall.SIGHUP)
		go func() {
			<-stop
			stty(state)
			os.Exit(1)
		}()
	}
	// Establish HTTP/2 before both directions want the connection.
	if _, err := c.text("GET", "/v1/guests", ""); err != nil {
		return err
	}
	ctx := context.Background()
	if line != "" {
		err = c.remote().Exec(ctx, line, os.Stdin, os.Stdout, raw)
	} else if len(name) == 0 {
		err = c.remote().Shell(ctx, os.Stdin, os.Stdout, raw)
	} else {
		err = c.remote().Attach(ctx, console.Target{Name: name[0]}, os.Stdin, os.Stdout)
	}
	if raw {
		fmt.Print("\r\n")
	}
	return err
}
