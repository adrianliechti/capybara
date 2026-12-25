package guest

import "testing"

func TestComposeCommand(t *testing.T) {
	var c Config
	if err := c.ParseLaunch([]byte("compose --file=/mnt/main/app/compose.yml -p shop up -d api worker")); err != "" {
		t.Fatal(err)
	}
	p := &c.Project
	var id [48]byte
	if !c.Detach || string(p.Action) != "up" || string(p.Services[1]) != "worker" || p.Count != 2 || string(id[:p.ID(id[:])]) != "compose-shop" {
		t.Fatalf("%+v", p)
	}
	if !p.AllowsInput([]byte("/mnt/main/app/.env")) || p.AllowsInput([]byte("/mnt/main/other/.env")) || p.AllowsInput([]byte("/mnt/main/app2/.env")) {
		t.Fatal("project directory must be an exact prefix")
	}
	for input, want := range map[string]string{
		"config -q": "compose-default", "ps -f dev/compose.yml": "compose-dev",
		"down -f /mnt/main/compose.yaml": "compose-default", "logs -p test": "compose-test",
		"ps -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/":                  "compose-disk-842422f2",
		"up -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/compose.yml":       "compose-disk-842422f2",
		"ps -f /mnt/by-uuid/842422f2-6813-4f41-9ffb-d0297db0a305/shop/compose.yaml": "compose-shop",
	} {
		if err := p.Parse([]byte(input)); err != "" || string(id[:p.ID(id[:])]) != want {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{"", "up -p", "-p ../a up", "up --bad", "logs -d", "config -d", "-f a -f b up", "-p a --project-name b up", "up -q", "ps --protocol tcp", "port name", "port --protocol dns app 123", "port db 0", "port db 65536", "down extra", "up -d --exit-code-from db", "--exit-code-from a exec web sh", "config --services --images", "up --services", "ps --exit-code-from a"} {
		if p.Parse([]byte(input)) == "" {
			t.Errorf("accepted %q", input)
		}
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
