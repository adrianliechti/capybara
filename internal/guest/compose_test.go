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
	} {
		if err := p.Parse([]byte(input)); err != "" || string(id[:p.ID(id[:])]) != want {
			t.Fatal(input, err)
		}
	}
	for _, input := range []string{"", "up -p", "-p ../a up", "up --bad", "logs -d", "config -d", "-f a -f b up", "-p a --project-name b up", "up -q", "ps extra"} {
		if p.Parse([]byte(input)) == "" {
			t.Errorf("accepted %q", input)
		}
	}
}
