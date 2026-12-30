package shell

import "testing"

func TestNFSCommands(t *testing.T) {
	for _, line := range []string{"", "on", "off", "remove docs", "remove /"} {
		if _, ok := ParseNFS([]byte(line)); !ok || !SystemCommand([]byte("nfs "+line)) {
			t.Errorf("rejected %q", line)
		}
	}
	for _, tc := range []struct {
		line, name, dir, client string
		ip, mask                uint32
	}{
		{"add / *", "/", "/", "*", 0, 0},
		{"add / / '*'", "/", "/", "*", 0, 0},
		{"add / 192.168.1.0/24", "/", "/", "192.168.1.0/24", 0xc0a80100, 0xffffff00},
		{"add photos '/mnt/USB/Phone Photos' 10.1.2.3", "photos", "/mnt/USB/Phone Photos", "10.1.2.3", 0x0a010203, 0xffffffff},
		{"add src /src 10.0.1.32/27", "src", "/src", "10.0.1.32/27", 0x0a000120, 0xffffffe0},
		{"add doc /doc 0.0.0.0/0", "doc", "/doc", "0.0.0.0/0", 0, 0},
		{"add data /vault 203.0.113.255/32", "data", "/vault", "203.0.113.255/32", 0xcb0071ff, 0xffffffff},
	} {
		c, valid := ParseNFS([]byte(tc.line))
		if !valid || !SystemCommand([]byte("nfs "+tc.line)) || string(c.Name) != tc.name || string(c.Dir) != tc.dir || string(c.Client) != tc.client || c.Network != tc.ip || c.Mask != tc.mask {
			t.Errorf("%s parsed as %+v, %t", tc.line, c, valid)
		}
	}
}

func TestNFSRejectsAmbiguousGrants(t *testing.T) {
	for _, line := range []string{
		"on *", "on 10.0.0.1", "off /", "remove", "remove / *", "remove a/b",
		"add", "add /", "add / /", "add / /dir *", "add docs / *", "add . /docs *", "add .. /docs *",
		"add a/b /docs *", "add docs /docs", "add docs /docs * rw", "add docs relative *",
		"add a /dir/../secret *", "add a //secret *", "add a '/mnt/USB/dir *", "add a /dir *\non", "add a /dir *;off",
	} {
		if _, ok := ParseNFS([]byte(line)); ok || SystemCommand([]byte("nfs "+line)) {
			t.Errorf("accepted %q", line)
		}
	}
	for _, rule := range []string{"", "ro", "rw", "any", "**", "10.*", "10.1.1", "10.1.0.1.", "1.2..4", "1.2.3.256", "010.0.0.1", "1.2.3.4/", "10.0.0.0/-1", "10.1.2.3/8", "10.0.0.0/08", "10.0.0.0/33", "10.0.0.0/8/8", "::1", "0.0.0.0", "255.255.255.255"} {
		for _, prefix := range []string{"add a /dir ", "add / ", "add / / "} {
			if _, ok := ParseNFS([]byte(prefix + rule)); ok {
				t.Errorf("accepted %q", prefix+rule)
			}
		}
	}
}
