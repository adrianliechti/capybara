//go:build ignore

package main

import (
	_ "embed"
	"testing/fstest"
	"time"

	"github.com/adrianliechti/roomette"
	"github.com/adrianliechti/roomette/virtiofs"
)

//go:embed wingman
var executable []byte

//go:embed bubblewrap.deb
var bubblewrap []byte

// The large CLI stays file-backed. Linux faults in the executable pages it
// actually uses over a read-only VirtIO FS mount. No host path is shared.
func init() {
	addTools = func(cfg *roomette.Config) {
		cfg.Memory = 384 << 20
		files := fstest.MapFS{
			"wingman":        {Data: executable, Mode: 0555},
			"bubblewrap.deb": {Data: bubblewrap, Mode: 0444},
		}
		cfg.Shares = []roomette.Share{{
			Tag: "tools", FS: virtiofs.FromFS(files), Timeout: time.Hour,
		}}
		cfg.InitFiles["kw/layer/usr/local/sbin/kw-init"] = []byte(debianSetup + mountTools + debianShell)
	}
}

const mountTools = `
mkdir -p /run/tools
if mount -t virtiofs -o ro,nodev,nosuid tools /run/tools &&
   dpkg-deb -x /run/tools/bubblewrap.deb /run/bubblewrap; then
    export PATH=/run/tools:/run/bubblewrap/usr/bin:$PATH
    mkdir -p /workspace && cd /workspace
    echo 'Wingman CLI ready. Set WINGMAN_URL and WINGMAN_TOKEN here, then run wingman.'
else
    echo 'Could not load the Wingman CLI and its sandbox.' >&2
fi
`
