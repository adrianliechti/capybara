//go:build ignore

package main

import (
	"context"

	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/accel/capybara"
)

func runLinux(cfg roomette.Config) error {
	cfg.Accelerator = capybara.Open
	return roomette.Run(context.Background(), cfg)
}
