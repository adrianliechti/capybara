package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/update"
)

// versions is what the service says about itself, see guest/update.go.
type versions struct {
	Version   string `json:"version"`
	Slot      string `json:"slot"`
	State     string `json:"state"`
	Left      int    `json:"seconds_left"`
	Other     string `json:"other"`
	TakenBack string `json:"taken_back"`
	Reason    string `json:"reason"`
	Problem   string `json:"problem"`
}

func (c *client) versions(ctx context.Context) (v versions, err error) {
	text, err := c.textContext(ctx, "GET", "/v1/update", "")
	if err == nil {
		err = json.Unmarshal([]byte(text), &v)
	}
	return v, err
}

func (v *versions) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "version  %s", v.Version)
	if v.Slot == "" {
		fmt.Fprintf(&b, "\n%s\n", v.Problem)
		return b.String()
	}
	fmt.Fprintf(&b, ", in slot %s", v.Slot)
	switch {
	case v.State == "restarting":
		b.WriteString(", about to restart")
	case v.State == "trial" && v.Problem != "":
		fmt.Fprintf(&b, ", on trial: %s", v.Problem)
	case v.State == "trial":
		fmt.Fprintf(&b, ", on trial for %d s more", v.Left)
	}
	other := v.Other
	if other == "" {
		other = "none"
	}
	fmt.Fprintf(&b, "\nother    %s\n", other)
	if v.TakenBack != "" {
		fmt.Fprintf(&b, "Version %s was taken back: %s\n", v.TakenBack, v.Reason)
	}
	return b.String()
}

// update shows the versions, sends a new one or goes to the other one.
func (c *client) update(args []string, password string) error {
	before, err := c.versions(context.Background())
	if err != nil {
		return err
	}
	if len(args) == 0 {
		fmt.Print(before.String())
		return nil
	}
	if before.Slot == "" {
		return errors.New(before.Problem)
	}
	target := before.Other
	if args[0] == "switch" {
		if _, err := c.text("POST", "/v1/update/switch", ""); err != nil {
			return err
		}
	} else {
		data, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		const at = update.HeaderSector * block.SectorSize
		var h update.Header
		if len(data) < update.HeadSectors*block.SectorSize || !h.Read(data[at:][:block.SectorSize]) || uint64(len(data)) != h.Size {
			return fmt.Errorf("%s is no update, or it is damaged", args[0])
		}
		target = string(h.Version())
		fmt.Printf("Sending version %s, %d MiB.\n", target, len(data)>>20)
		resp, err := c.do("PUT", "/v1/update", bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return err
		}
		resp.Body.Close()
	}
	fmt.Printf("The machine starts again with version %s.\n", target)
	return follow(c.again, password, before.Slot, time.Second, 10*time.Second, 10*time.Minute)
}

// again has the same session on another connection.
func (c *client) again() *client {
	t := c.http.Transport.(*http.Transport).Clone()
	return &client{base: c.base, session: c.session, http: &http.Client{Transport: t}}
}

// follow waits until the machine has decided about the new version. Each
// question has a connection of its own, since nobody may ever say that the one
// from before the restart is dead. The machine forgets the session when it starts.
func follow(dial func() *client, password, old string, pause, patience, limit time.Duration) error {
	told, session := false, ""
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(pause) {
		c := dial()
		if session != "" {
			c.session = session
		}
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		v, err := c.versions(ctx)
		if no := (refused{}); errors.As(err, &no) && no.code == http.StatusUnauthorized {
			if err = c.logIn(ctx, password); err == nil {
				session = c.session
				v, err = c.versions(ctx)
			}
		}
		cancel()
		c.http.CloseIdleConnections()
		var no refused
		switch {
		case errors.As(err, &no):
			return err
		case err != nil: // it is gone until the machine is back
		case v.State == "restarting":
		case v.Slot == old && v.TakenBack != "":
			return fmt.Errorf("version %s was taken back: %s\nVersion %s runs again", v.TakenBack, v.Reason, v.Version)
		case v.Slot == old:
			return fmt.Errorf("version %s runs again, and nobody knows why", v.Version)
		case v.State == "kept":
			fmt.Printf("Version %s works and stays.\n", v.Version)
			return nil
		case !told:
			told = true
			fmt.Printf("Version %s runs. It stays if it works for a minute.\n", v.Version)
		}
	}
	return errors.New("the machine does not answer any more. It goes back to the version before by itself")
}
