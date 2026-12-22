//go:build ignore

package main

import (
	"context"

	"github.com/adrianliechti/roomette"
)

func runLinux(cfg roomette.Config) error {
	return roomette.Run(context.Background(), cfg)
}
