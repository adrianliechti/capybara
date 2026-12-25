package files

import "testing"

func TestPaths(t *testing.T) {
	for name, want := range map[string]string{"": "/mnt/main", "/": "/", "some/file": "/mnt/main/some/file", "/mnt/usb/dir/": "/mnt/usb/dir", "../data": "", "/mnt/main/../../x": "", "/dev/vda": "", "/mnt/main/api.key\x00x": "", "/mnt-other/secret": ""} {
		got, err := Path(name)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", name, got, err)
		}
	}
}
