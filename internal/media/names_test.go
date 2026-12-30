package media

import (
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

func TestSharedPathsAndChanges(t *testing.T) {
	for _, kind := range []string{"exFAT", "ext4", "NTFS", "APFS"} {
		t.Run(kind, func(t *testing.T) {
			v := mount(t, fixture(t, kind), kind)
			for _, pair := range [][2]string{{"Name", "name"}, {"Grüezi", "GRÜEZI"}, {"K", "K"}, {"Case 1", "CASE 1"}, {"straße", "Straße"}} {
				a, b := []byte(pair[0]), []byte(pair[1])
				if v.SameName(a, b) && v.PathHash(append([]byte("dir/"), a...)) != v.PathHash(append([]byte("dir/"), b...)) {
					t.Fatalf("path hash differs for equivalent names %q and %q", a, b)
				}
			}
			prev := v.Changes()
			check := func(r fs.Result) {
				t.Helper()
				if r != fs.OK || v.Changes() == prev {
					t.Fatalf("mutation: %v, change %d to %d", r, prev, v.Changes())
				}
				prev = v.Changes()
			}
			a, b := []byte("upload"), []byte("result")
			check(v.Create(a, false, 0644, testTime))
			_, r := v.HostIO(fs.HostWrite, a, 0, []byte("abc"), testTime)
			check(r)
			check(v.Rename(a, b, false, testTime))
			var entry fs.HostEntry
			if r := v.Stat(b, &entry); r != fs.OK || entry.Size != 3 || v.Changes() != prev {
				t.Fatalf("stat: %v, change %d to %d", r, prev, v.Changes())
			}
			if _, r := v.ReadDir(nil, 0, make([]fs.HostEntry, 8), nil); r != fs.OK || v.Changes() != prev {
				t.Fatalf("readdir: %v, change %d to %d", r, prev, v.Changes())
			}
			_, r = v.HostIO(fs.HostUnlink, b, 0, nil, testTime)
			check(r)
		})
	}
}
