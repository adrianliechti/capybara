package guest

import "testing"

func TestVolumePaths(t *testing.T) {
	for key, want := range map[string]string{
		"db": "db", "/mnt/archive/.volumes/db": "db",
		"/mnt/by-uuid/d7e126ab-6fb0-4742-abe7-e6d4a351a31b/.volumes/logs": "logs",
		"usb:db": "", "sata2:backup": "", "/mnt/db": "", "/mnt/list/.volumes/..": "", "/mnt/a/.volumes/sub/name": "",
		"/mnt/by-uuid/a/.volumes/pg": "", "/mnt/../.volumes/pg": "", "/mnt/main/.volumes/.files": "",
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
