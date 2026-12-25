package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"text/tabwriter"

	"github.com/adrianliechti/capybara/internal/files"
)

func (c *client) fileCommand(op string, args []string) error {
	var remote string
	if len(args) > 0 {
		remote = args[0]
	}
	if op == "put" {
		remote = filepath.Base(args[0])
		if len(args) > 1 {
			remote = args[1]
		}
	}
	name, err := files.Path(remote)
	if err != nil {
		return fmt.Errorf("invalid remote path %q", remote)
	}
	endpoint := "/v1/files?path=" + url.QueryEscape(name)
	if op == "put" {
		file, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil {
			return err
		}
		if !stat.Mode().IsRegular() {
			return errors.New("expected an ordinary file")
		}
		resp, err := c.do("PUT", endpoint, file, stat.Size())
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	resp, err := c.do("GET", endpoint, nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	kind := resp.Header.Get("Capybara-Type")
	switch op {
	case "files":
		if kind != "directory" {
			return fmt.Errorf("%s is not a directory", name)
		}
		var entries []files.Entry
		if err := json.NewDecoder(resp.Body).Decode(&entries); err != nil {
			return err
		}
		for _, e := range entries {
			if e.Directory {
				fmt.Printf("%12s  %s/\n", "", e.Base)
			} else if e.Volume != "" {
				fmt.Printf("%-5s  %12d  %s\n", e.Volume, e.Bytes, e.Base)
			} else {
				fmt.Printf("%12d  %s\n", e.Bytes, e.Base)
			}
		}
		return nil
	case "get":
		if kind != "file" {
			return fmt.Errorf("%s is not a file", name)
		}
		if len(args) == 1 || args[1] == "-" {
			_, err = io.Copy(os.Stdout, resp.Body)
			return err
		}
		file, err := os.OpenFile(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(file, resp.Body)
		if closed := file.Close(); err == nil {
			err = closed
		}
		if err != nil {
			os.Remove(args[1])
		}
		return err
	}
	return errors.New(usage)
}

func (c *client) disks(out io.Writer) error {
	resp, err := c.do("GET", "/v1/machine", nil, 0)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var machine struct {
		Drives []struct {
			Name, Mount, UUID, Model, Problem, User string
			Bytes                                   uint64
			MountConflict                           string `json:"mount_conflict"`
			DuplicateUUID                           bool   `json:"duplicate_uuid"`
			Path                                    string `json:"device_path"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&machine); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "DEVICE\tSIZE\tMOUNT\tUUID\tPORT\tDETAILS")
	for _, d := range machine.Drives {
		if d.Mount != "" {
			d.Mount = "/mnt/" + d.Mount
		} else if d.MountConflict != "" {
			d.Mount = "/mnt/" + d.MountConflict + " (duplicate)"
		}
		if d.DuplicateUUID {
			d.UUID += " (duplicate)"
		}
		details := d.Model
		if d.Problem != "" {
			details = d.Problem
		} else if d.User != "" {
			details += " in use by " + d.User
		}
		fmt.Fprintf(w, "%s\t%d MiB\t%s\t%s\t%s\t%s\n", d.Name, d.Bytes>>20, d.Mount, d.UUID, d.Path, details)
	}
	return w.Flush()
}
