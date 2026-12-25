package files

import "testing"

func TestPaths(t *testing.T) {
	for name, want := range map[string]string{
		"": "/", "/": "/", ".": "/", "some/file": "/some/file",
		"/etc/example": "/etc/example", "/mnt-other/file": "/mnt-other/file",
		"mnt/usb/dir/": "/mnt/usb/dir", "/mnt/usb/dir/": "/mnt/usb/dir",
		"../data": "", "/../../x": "", "/api.key\x00x": "",
	} {
		got, err := Path(name)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", name, got, err)
		}
	}
}
