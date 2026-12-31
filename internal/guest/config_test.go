package guest

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	var c Config
	if err := c.Parse([]byte("image=mola memory=512\ncpus=2  disk=web disk=logs\nforward=8080:80 autostart=on restart=on\n")); err != "" {
		t.Fatal(err)
	}
	if string(c.Image) != "mola" || c.Memory != 512 || c.CPUs != 2 || !c.Autostart || !c.Restart || c.DiskCount != 2 ||
		!c.HasDisk([]byte("logs")) || c.HasDisk([]byte("log")) || c.ForwardCount != 1 || c.Forwards[0] != (Forward{Host: 8080, Guest: 80}) {
		t.Fatalf("%+v", c)
	}
	if err := c.Parse([]byte("network=own")); err != "" || c.Network != (Network{Own: true}) {
		t.Fatal(err, c.Network)
	}
	if err := c.Parse([]byte("address=192.168.1.50/20,192.168.0.1")); err != "" || c.Network != (Network{true, 0xc0a80132, 0xfffff000, 0xc0a80001}) {
		t.Fatal(err, c.Network)
	}
	if err := c.Parse([]byte("address=10.1.2.3/8")); err != "" || c.Network != (Network{true, 0x0a010203, 0xff000000, 0}) {
		t.Fatal(err, c.Network)
	}
	if err := c.Parse([]byte("image=program guest=native files=app-data arg=-a arg=x=y env=PORT=12 env=EMPTY=")); err != "" ||
		string(c.Kind) != "native" || string(c.Files) != "app-data" || c.ArgCount != 2 || string(c.Args[1]) != "x=y" ||
		c.EnvCount != 2 || !c.HasEnv([]byte("PORT")) || c.HasEnv([]byte("POR")) || string(c.Env[1]) != "EMPTY=" {
		t.Fatal(err, c)
	}
	if err := c.Parse([]byte("run=ghcr.io/a/b:1@sha256:0 arg=-v env=A=1")); err != "" || string(c.Run) != "ghcr.io/a/b:1@sha256:0" || c.ArgCount != 1 || c.EnvCount != 1 {
		t.Fatal(err, c)
	}
	if err := c.Parse([]byte("guest=native hypervisor=on")); err != "" || !c.Hypervisor {
		t.Fatal("hypervisor", err)
	}
	if err := c.Parse([]byte("guest=native display=on")); err != "" || !c.Display {
		t.Fatal("display", err)
	}
	if err := c.Parse([]byte("guest=native console=on")); err != "" || !c.Console || c.Restart || c.Grow {
		t.Fatal("console alone", err)
	}
	if err := c.Parse([]byte("guest=native grow=on files=data console=on restart=always")); err != "" || !c.Console || !c.Grow || !c.Restart || !c.RestartAlways {
		t.Fatal("console with storage and restarts", err)
	}
	for _, text := range []string{"", "console=off grow=off restart=off", "restart=always restart=off"} {
		if err := c.Parse([]byte(text)); err != "" || c.Console || c.Grow || c.Files != nil || c.Own || c.Restart || c.RestartAlways || c.Hypervisor || c.Display || c.Memory != 256 || c.CPUs != 1 || c.DiskCount != 0 {
			t.Fatal("defaults", text, err)
		}
	}
	for text, want := range map[string]string{
		"mola":                               "key=value",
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
		"files=one files=two":                "one volume",
		"files=usb":                          "one volume",
		"files=home":                         "guest=native",
		"guest=mola arg=one":                 "guest=native",
		"guest=mola hypervisor=on":           "guest=native",
		"guest=mola display=on":              "guest=native",
		"guest=native console=yes":           "on or off",
		"guest=native grow=on":               "needs files",
		"guest=native grow=1 files=home":     "on or off",
		"guest=mola grow=on files=data":      "guest=native",
		"guest=native hypervisor=yes":        "on or off",
		"image=timmy env=A=1":                "require run",
		"guest=mola run=nginx":               "guest=timmy",
		"guest=native run=nginx":             "guest=timmy",
		"run=nginx run=redis":                "twice",
		"run=nginx files=home":               "guest=native",
		"env=1BAD=1":                         "NAME=value",
		"env=BAD":                            "NAME=value",
		"env==bad":                           "NAME=value",
		"env=ABC=one env=ABC=two":            "twice",
		"env=CAPYBARA_VM=abc":                "reserved",
		"env=CAPYBARA_NETWORK=on":            "reserved",
		strings.Repeat("arg=x ", MaxArgs+1):  "too many arguments",
		"files=/mnt/backup/.volumes/data":    "main disk",
		"files=../data":                      "main disk",
		"files=.":                            "one volume",
		"files=app disk=app":                 "both files and disk",
		"disk=app files=app":                 "both files and disk",
		"files=" + strings.Repeat("a", 33):   "one volume",
		"guest=windows":                      "guest",
		"color=red":                          "unknown",
		"autostart=yes":                      "autostart",
		"restart=1":                          "restart",
		"network=mine":                       "network must be own or shared",
		"address=10.0.0.5":                   "address must be",
		"address=10.0.0.5/":                  "address must be",
		"address=10.0.0.5/31":                "address must be",
		"address=10.0.0.256/24":              "address must be",
		"address=10.0.0.0/24":                "address must be",
		"address=10.0.0.255/24":              "address must be",
		"address=10.0.0.5/24,":               "address must be",
		"address=10.0.0.5/24,10.0.1.1":       "address must be",
		"address=10.0.0.5/24,10.0.0.5":       "address must be",
		"address=127.0.0.5/8":                "address must be",
		"image=\xff":                         "ASCII",
		strings.Repeat(" ", MaxConfig+1):     "long",
	} {
		if err := c.Parse([]byte(text)); !strings.Contains(err, want) || err == "" {
			t.Errorf("%q: %q, want %q", text, err, want)
		}
	}
}

func TestWholeDisk(t *testing.T) {
	for name, want := range map[string]int{
		"usb": 1, "usb2": 2, "usb9": 9, "": 0, "us": 0, "usb1": 0, "usb0": 0, "usb10": 0, "usba": 0, "data": 0, "usb:x": 0,
		"usb22": 0, "sata": 11, "sata2": 12, "sata9": 19, "scsi": 21, "scsi4": 24, "scsi1": 0, "sata1": 0, "sat": 0, "2": 0,
	} {
		if got := WholeDisk([]byte(name)); got != want {
			t.Errorf("%q is disk %d, not %d", name, want, got)
		}
	}
	var c Config
	if err := c.Parse([]byte("disk=usb disk=/mnt/backup/.volumes/data disk=usb2")); err != "" || c.DiskCount != 3 || !c.HasDisk([]byte("/mnt/backup/.volumes/data")) {
		t.Fatal(err)
	}
}

func TestPublishedPorts(t *testing.T) {
	var c Config
	if err := c.ParseRun([]byte("-p 127.0.0.1:1053:53/tcp -p1053:53/udp -p 192.168.1.5:1053:443 app")); err != "" {
		t.Fatal(err)
	}
	want := []Forward{
		{Host: 1053, Guest: 53, IP: 0x7f000001},
		{Host: 1053, Guest: 53, UDP: true},
		{Host: 1053, Guest: 443, IP: 0xc0a80105},
	}
	if c.ForwardCount != len(want) {
		t.Fatal(c.ForwardCount)
	}
	for i, f := range want {
		if c.Forwards[i] != f {
			t.Errorf("port %d: %+v, want %+v", i, c.Forwards[i], f)
		}
	}
	for _, bad := range []string{"-p 22:22", "-p 1900:8/udp -p 1900:9/udp", "-p 8080:80 -p 127.0.0.1:8080:1", "-p :8080:80", "-p 0.0.0.1:80:80", "-p 1:2/", "-p 1:2/sctp", "-p 127.1:80:80", "-p 1:2:3:4"} {
		if err := c.ParseRun([]byte(bad + " image")); err == "" {
			t.Error("accepted", bad)
		}
	}
	if err := c.ParseRun([]byte("--name api -p 8443:443 image")); err != "" {
		t.Fatal(err)
	}
	if err := c.ParseRun([]byte("--name sshd image")); err == "" {
		t.Fatal("accepted the name of the SSH server")
	}
	if err := c.Parse([]byte("network=own forward=22:22")); err != "" {
		t.Fatal(err)
	}
}

func TestWriteback(t *testing.T) {
	var c Config
	for _, config := range []string{"guest=native files=work", "guest=native files=work writeback=on", "writeback=on guest=native files=work"} {
		if err := c.Parse([]byte(config)); err != "" || !c.Writeback {
			t.Fatal("writeback rejected", config, err)
		}
	}
	for _, config := range []string{"guest=native files=work writeback=off", "writeback=off guest=native files=work", "guest=native"} {
		if err := c.Parse([]byte(config)); err != "" || c.Writeback {
			t.Fatal("unexpected writeback", config, err)
		}
	}
	for _, config := range []string{"guest=native writeback=on", "guest=timmy files=work writeback=on", "guest=native files=work writeback=yes"} {
		if c.Parse([]byte(config)) == "" {
			t.Fatal("accepted", config)
		}
	}
}
