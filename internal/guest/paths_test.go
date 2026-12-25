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
