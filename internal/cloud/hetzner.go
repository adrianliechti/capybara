package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

const hetznerURL = "http://169.254.169.254/hetzner/v1/metadata/"

// The document with everything is YAML. Its parts are texts and JSON.
func hetzner(ctx context.Context, get Get, h Hardware) (*Instance, error) {
	id, err := get(ctx, hetznerURL+"instance-id")
	if err != nil {
		return nil, err
	}
	// The firmware has the same number. Another one is from another server.
	in := &Instance{ID: strings.TrimSpace(string(id))}
	if in.ID == "" || in.ID != h.Serial {
		return nil, errors.New("the answer is not for this server")
	}
	name, err := get(ctx, hetznerURL+"hostname")
	if err != nil && !errors.Is(err, ErrNone) {
		return nil, err
	}
	in.Name = strings.TrimSpace(string(name))
	keys, err := get(ctx, hetznerURL+"public-keys")
	if errors.Is(err, ErrNone) {
		return in, nil
	} else if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(keys))) == 0 {
		return in, nil
	}
	if json.Unmarshal(keys, &in.Keys) != nil {
		return nil, errors.New("the SSH keys have an unknown format")
	}
	return in, nil
}
