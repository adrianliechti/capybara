package guest

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	var c Config
	if err := c.Parse([]byte("image=debian memory=512\ncpus=2  disk=web disk=logs\nforward=8080:80 autostart=on restart=on\n")); err != "" {
		t.Fatal(err)
	}
	if string(c.Image) != "debian" || c.Memory != 512 || c.CPUs != 2 || !c.Autostart || !c.Restart || c.DiskCount != 2 ||
		!c.HasDisk([]byte("logs")) || c.HasDisk([]byte("log")) || c.ForwardCount != 1 || c.Forwards[0] != (Forward{8080, 80}) {
		t.Fatalf("%+v", c)
	}
	if err := c.Parse(nil); err != "" || c.Restart || c.Memory != 256 || c.CPUs != 1 || c.DiskCount != 0 {
		t.Fatal("defaults", err)
	}
	for text, want := range map[string]string{
		"debian":                             "key=value",
		"image=":                             "key=value",
		"memory=1":                           "memory",
		"memory=99999999999999999999":        "memory",
		"cpus=0":                             "cpus",
		"cpus=-1":                            "cpus",
		"disk=a disk=a":                      "twice",
		"disk=a disk=b disk=c disk=d disk=e": "too many",
		"forward=80":                         "HOST:GUEST",
		"forward=80:":                        "HOST:GUEST",
		"forward=80:65536":                   "HOST:GUEST",
		"guest=windows":                      "guest",
		"color=red":                          "unknown",
		"autostart=yes":                      "autostart",
		"restart=1":                          "restart",
		"image=\xff":                         "ASCII",
		strings.Repeat(" ", MaxConfig+1):     "long",
	} {
		if err := c.Parse([]byte(text)); !strings.Contains(err, want) || err == "" {
			t.Errorf("%q: %q, want %q", text, err, want)
		}
	}
}

func TestUSBDisk(t *testing.T) {
	for name, want := range map[string]int{
		"usb": 1, "usb2": 2, "usb9": 9, "": 0, "us": 0, "usb1": 0, "usb0": 0, "usb10": 0, "usba": 0, "data": 0, "usb:x": 0,
	} {
		if got := USBDisk([]byte(name)); got != want {
			t.Errorf("%q is disk %d, not %d", name, want, got)
		}
	}
	var c Config
	if err := c.Parse([]byte("disk=usb disk=usb:data disk=usb2")); err != "" || c.DiskCount != 3 || !c.HasDisk([]byte("usb:data")) {
		t.Fatal(err)
	}
}
