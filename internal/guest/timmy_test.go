package guest

import (
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	var c Config
	cmd := `run --rm -dit --name app -m 2G --cpus=3 -p8080:80 --env COLOR="sea green" -e EMPTY= -v /mnt/second/.volumes/data:/var/lib/data:ro,nocopy --volume=logs:/logs registry:5000/team/image:tag sh -c 'echo "$COLOR"' "" a\ b x=y -v --env`
	if problem := c.ParseLaunch([]byte(cmd)); problem != "" {
		t.Fatal(problem)
	}
	if string(c.Name) != "app" || !c.Detach || !c.TTY || !c.Interactive || c.CPUs != 3 || c.Memory != 2048 || c.ForwardCount != 1 || c.Forwards[0] != (Forward{Host: 8080, Guest: 80}) {
		t.Fatalf("options: %+v", c)
	}
	if string(c.Run) != "registry:5000/team/image:tag" || c.EnvCount != 2 || string(c.Env[0]) != "COLOR=sea green" || string(c.Env[1]) != "EMPTY=" {
		t.Fatal("run or env", c)
	}
	if c.DiskCount != 2 || !c.HasDisk([]byte("/mnt/second/.volumes/data")) || !c.HasDisk([]byte("logs")) || !c.Mounts[0].ReadOnly || !c.Mounts[0].NoCopy || string(c.Mounts[1].Target) != "/logs" {
		t.Fatal("mounts", c)
	}
	args := []string{"sh", "-c", `echo "$COLOR"`, "", "a b", "x=y", "-v", "--env"}
	if c.ArgCount != len(args) {
		t.Fatal(c.ArgCount)
	}
	for i, a := range args {
		if string(c.Args[i]) != a {
			t.Errorf("argument %d: %q, want %q", i, c.Args[i], a)
		}
	}
	for _, cmd := range []string{"-it postgres", "--interactive --tty postgres", "-t -i -- postgres", "-ti postgres"} {
		if problem := c.ParseRun([]byte(cmd)); problem != "" || !c.Interactive || !c.TTY || c.Detach || c.DiskCount != 0 || string(c.Run) != "postgres" || c.ArgCount != 0 || c.Memory != 1024 {
			t.Fatal(cmd, problem, c)
		}
	}
	if problem := c.ParseRun([]byte("--mount type=volume,source=/mnt/backup/.volumes/data,destination=/pg,readonly,volume-nocopy box")); problem != "" || string(c.Disks[0]) != "/mnt/backup/.volumes/data" || !c.Mounts[0].NoCopy || !c.Mounts[0].ReadOnly || string(c.Mounts[0].Target) != "/pg" {
		t.Fatal(problem, c)
	}
	if problem := c.ParseRun([]byte("box")); problem != "" || c.Interactive || c.TTY || c.Detach {
		t.Fatalf("defaults: %s, %+v", problem, c)
	}
	if problem := c.ParseLaunch([]byte("run=box disk=cache mount=/mnt/backup/.volumes/data:/data:rw")); problem != "" || c.Mounts[0].Target != nil || c.Mounts[1].ReadOnly || !c.TTY || !c.Interactive {
		t.Fatalf("saved: %s, %+v", problem, c)
	}
}

func TestBadRun(t *testing.T) {
	tests := map[string]string{
		"--mount type=bind,src=/,dst=/db box":      "named",
		"--mount src=/host,dst=/db box":            "named",
		"--mount src=vol,dst=/a/../b box":          "directory",
		"--mount src=vol,dst=/db,ro=no box":        "no value",
		"--mount src=vol,source=other,dst=/db box": "named",
		"--mount dst=/db box":                      "named",
		"--mount src=v,dst=relative box":           "absolute",
		"":                                         "image", "-it": "image", "--rm -d --": "image", "''": "image",
		"--bogus box": "unknown option", "-ix box": "combined", "-e": "value", "-e A box": "NAME=value", "-e X=1 --env=X=2 box": "twice",
		"-e CAPYBARA_VM=bad box": "reserved", "-e 1X=bad box": "NAME=value", "--name api box": "name", "--name /a box": "name", "--name 123 box": "name",
		"--name a --name b box": "twice", "-m63m box": "memory", "--memory 100g box": "memory", "--cpus 17 box": "cpus",
		"-p 80 box": "HOST:GUEST", "-p 0:8000 box": "HOST:GUEST", "-v /host:/dir box": "named", "-v usb:/dir box": "named", "-v d:relative box": "named",
		"-v .files:/dir box": "named", "-v /mnt/main:/dir box": "named", "-v sata0:d:/dir box": "named", "-v d:/a/../b box": "directory", "-v d:/ box": "directory", "-v d:/srv//b box": "directory",
		"-v d:/a:ro,rw box": "twice", "-v d:/a:bad box": "options", "-v d:/a -v d:/b box": "twice", "-v d:/a -v e:/a box": "twice",
		"-v a:/a -v b:/b -v c:/c -v d:/d -v e:/e box": "too many", "box 'oops": "quote", "box \\": "escape", "box \x00": "ASCII",
		strings.Repeat("A", MaxConfig+1): "long",
	}
	for line, want := range tests {
		var c Config
		if got := c.ParseRun([]byte(line)); !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want %q", line, got, want)
		}
	}
	for _, line := range []string{"guest=timmy", "guest=mola mount=a:/dir", "run=x disk=a mount=a:/dir", "run=x disk=a disk=b", "guest=native mount=a:/dir", "guest=timmy mount=pg:/db"} {
		var c Config
		if problem := c.Parse([]byte(line)); problem == "" {
			t.Errorf("accepted %q", line)
		}
	}
}

func FuzzRun(f *testing.F) {
	for _, s := range []string{"-it postgres", "-v :/", "--name", "-e 'A=b c' -- box", "-v data:/a:ro app"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		var c Config
		if c.ParseRun([]byte(text)) == "" {
			if len(c.Run) == 0 || c.Image != nil || c.Autostart || c.Restart || c.Files != nil {
				t.Fatal("unsafe command", text)
			}
			for i, v := range c.Disks[:c.DiskCount] {
				if !VolumeName(v) || c.Mounts[i].Target == nil {
					t.Fatal("invalid mount", text)
				}
			}
		}
	})
}

func TestBind(t *testing.T) {
	var c Config
	for _, cmd := range []string{"-v ./site:/srv:ro box", "-v /mnt/photos/site:/srv:ro box", "--mount type=bind,src=/mnt/main/file,dst=/srv,readonly box"} {
		if err := c.ParseRun([]byte(cmd)); err != "" || !c.Mounts[0].Bind || !c.Mounts[0].ReadOnly {
			t.Error(cmd, err)
		}
	}
	for _, cmd := range []string{"-v /mnt/main:/srv box", "-v ./../other:/srv box", "-v /mnt/main/.volumes:/srv box", "-v /mnt/main/file:/srv:nocopy box", "--mount type=bind,src=db,dst=/srv box", "--mount type=volume,src=/mnt/main/file,dst=/srv box", "-v usb:site:/srv box"} {
		if err := c.ParseRun([]byte(cmd)); err == "" {
			t.Errorf("accepted %q", cmd)
		}
	}
}
