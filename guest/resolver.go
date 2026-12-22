//go:build ignore

package main

import (
	"context"
	"net"
	"os"
)

// The EL0 process has no host filesystem or /etc/resolv.conf. Wingman
// supplies the DNS server to both the network utility and Roomette.
func configureNetwork() bool {
	server := os.Getenv("WINGMAN_DNS")
	if server == "" {
		return false
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server)
		},
	}
	return true
}
