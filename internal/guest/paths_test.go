package guest

import "testing"

func TestSplitMount(t *testing.T) {
	const id = "by-uuid/d7e126ab-6fb0-4742-abe7-e6d4a351a31b"
	for _, tt := range []struct{ path, disk, rest string }{
		{"/", "/", ""},
		{"/etc/hosts", "/", "etc/hosts"},
		{"/mnt-backup/log", "/", "mnt-backup/log"},
		{"/mnt/logs", "logs", ""},
		{"/mnt/logs/old", "logs", "old"},
		{"/mnt/" + id + "/note", id, "note"},
		{"/mnt/by-uuid/6789-ABCD/note", "by-uuid/6789-ABCD", "note"},
		{"/mnt/by-uuid/0123456789ABCDEF/docs/file", "by-uuid/0123456789ABCDEF", "docs/file"},
	} {
		disk, rest := SplitMount([]byte(tt.path))
		if string(disk) != tt.disk || string(rest) != tt.rest {
			t.Errorf("SplitMount(%q) = %q, %q", tt.path, disk, rest)
		}
	}
	for _, id := range []string{"12345678", "12345-789", "1234-XYZW", "1234-00A", "1234567890ABCDEG", "a7e126ab6-fb0-4742-abe7-e6d4a351a31b"} {
		if disk, _ := SplitMount([]byte("/mnt/by-uuid/" + id + "/file")); disk != nil {
			t.Errorf("accepted invalid serial %q", id)
		}
	}
	for _, path := range []string{"", "relative", "//mnt/data", "/mnt", "/mnt/", "/mnt//file", "/mnt/../note", "/mnt/main/file", "/mnt/by-uuid", "/mnt/by-uuid/bad/note"} {
		if disk, rest := SplitMount([]byte(path)); disk != nil || rest != nil {
			t.Errorf("invalid or virtual path %q resolved to %q, %q", path, disk, rest)
		}
	}
}

func TestVolumePaths(t *testing.T) {
	for key, want := range map[string]string{
		"db": "db", "/.volumes/db": "db", "/mnt/archive/.volumes/db": "db",
		"/.volumes/usb": "", "/mnt/main/.volumes/db": "",
		"/mnt/by-uuid/d7e126ab-6fb0-4742-abe7-e6d4a351a31b/.volumes/logs": "logs",
		"usb:db": "", "sata2:backup": "", "/mnt/db": "", "/mnt/list/.volumes/..": "", "/mnt/a/.volumes/sub/name": "",
		"/mnt/by-uuid/a/.volumes/pg": "", "/mnt/../.volumes/pg": "", "/.volumes/.files": "",
	} {
		if _, v := SplitVolume([]byte(key)); string(v) != want {
			t.Errorf("volume %q got %q", key, v)
		}
	}
}

func TestUSBRoute(t *testing.T) {
	for _, route := range []string{"1-1", "2-3.4", "1-12.30.10.2", "2-255.255.255.255.255.255.255.255"} {
		full := USBPath + route
		var c Config
		if string(USBRoute([]byte(full))) != route || c.Parse([]byte("disk="+full)) != "" || VolumeName([]byte(full)) || BindSource([]byte(full)) {
			t.Fatal(full)
		}
	}
	for _, route := range []string{"", "1", "0-1", "01-2", "1-01", "1-0", "1-2.", "1--3", "1-3-2", "1-256", "1-2..3", "1-1/2", "1-1.2.3.4.5.6.7.8.9", "../usb"} {
		var c Config
		if c.Parse([]byte("disk="+USBPath+route)) == "" {
			t.Fatal(route)
		}
	}
}
