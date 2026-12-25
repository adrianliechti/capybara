package guest

import "testing"

func TestComposeRoot(t *testing.T) {
	for _, file := range []string{"/", "/compose.yaml", "compose.yaml", ""} {
		p := Project{File: []byte(file)}
		if len(file) != 0 && file[0] == '/' && string(p.Directory()) != "/" {
			t.Errorf("wrong directory for %q: %q", file, p.Directory())
		}
		var id [48]byte
		if got := string(id[:p.ID(id[:])]); got != "compose-default" {
			t.Errorf("project %q got %q", file, got)
		}
		for _, name := range []string{"/compose.yaml", "/.env", "/config/worker.env", "/mnt-local/file"} {
			if !p.AllowsInput([]byte(name)) {
				t.Errorf("%q cannot read %q", file, name)
			}
		}
		for _, name := range []string{"/", "/mnt", "/mnt/archive/app.env", "/mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/.env", "relative"} {
			if p.AllowsInput([]byte(name)) {
				t.Errorf("%q allowed %q", file, name)
			}
		}
	}
}

func TestComposeCommand(t *testing.T) {
	var c Config
	if err := c.ParseLaunch([]byte("compose --file=/app/compose.yml -p shop up -d api worker")); err != "" {
		t.Fatal(err)
	}
	p := &c.Project
	var id [48]byte
	if !c.Detach || string(p.Action) != "up" || string(p.Services[1]) != "worker" || p.Count != 2 || string(id[:p.ID(id[:])]) != "compose-shop" {
		t.Fatalf("%+v", p)
	}
	if !p.AllowsInput([]byte("/app/.env")) || p.AllowsInput([]byte("/other/.env")) || p.AllowsInput([]byte("/app2/.env")) {
		t.Fatal("project directory must be an exact prefix")
	}
	for input, want := range map[string]string{
		"ps -f /._Foo.Test-2/compose.yaml":                          "compose-footest-2",
		"ps -f /___/compose.yaml":                                   "",
		"ps -f /abcdefghijklmnopqrstuvwxyz0123456789x/compose.yaml": "",
		"ps -p shop -f /___/compose.yaml":                           "compose-shop",
		"config -q":                                                 "compose-default", "ps -f dev/compose.yml": "compose-dev",
		"down -f /compose.yaml": "compose-default", "logs -p test": "compose-test",
		"ps -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/":                  "compose-disk-842422f2",
		"up -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/compose.yml":       "compose-disk-842422f2",
		"ps -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/shop/compose.yaml": "compose-shop",
	} {
		if err := p.Parse([]byte(input)); err != "" || string(id[:p.ID(id[:])]) != want {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{"", "up -p", "-p ../a up", "up --bad", "logs -d", "config -d", "--env-file", "--profile _bad up", "--profile= up", "-p a --project-name b up", "up -q", "ps --protocol tcp", "port name", "port --protocol dns app 123", "port db 0", "port db 65536", "down extra", "up -d --exit-code-from db", "--exit-code-from a exec web sh", "config --services --images", "up --services", "ps --exit-code-from a"} {
		if p.Parse([]byte(input)) == "" {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestComposeOptions(t *testing.T) {
	var p Project
	if err := p.Parse([]byte("up -f compose.yml --file other.yaml --env-file=base.env --env-file test.env --profile '*' --profile=foo.bar")); err != "" {
		t.Fatal(err)
	}
	if p.OptionCount != 5 || string(p.File) != "compose.yml" || p.Options[0].Flag != "-f" ||
		string(p.Options[0].Value) != "other.yaml" || p.Options[1].Flag != "--env-file" ||
		string(p.Options[2].Value) != "test.env" || string(p.Options[3].Value) != "*" || string(p.Options[4].Value) != "foo.bar" {
		t.Fatalf("options %+v", p.Options)
	}
	if err := p.Parse([]byte("up -f a -f b -f c -f d -f e -f f -f g -f h -f i -f j")); err == "" {
		t.Fatal("ignored excess overrides")
	}
}

func TestComposeSelection(t *testing.T) {
	var c Config
	if err := c.ParseProject([]byte("run=compose arg=db forward=5432:80 arg=web forward=8080:80 forward=8080:80/udp")); err != "" {
		t.Fatal(err)
	}
	for i, want := range []byte{1, 2, 2} {
		if got := c.Forwards[i].Service; got != want {
			t.Fatalf("owner of port %d: %d", i, got)
		}
	}
	if err := c.ParseProject([]byte("run=compose forward=5432:80 arg=db")); err == "" {
		t.Fatal("accepted a forward without an owner")
	}
	var p Project
	for _, line := range []string{"logs db init", "ps db", "port db 80", "port --protocol=udp db 80"} {
		if err := p.Parse([]byte(line)); err != "" || !p.Selects([]byte("db")) || p.Selects([]byte("web")) {
			t.Fatal(line, err)
		}
	}
	if p.Port != 80 || !p.UDP {
		t.Fatal("wrong UDP selection")
	}
}
