package guest

import "testing"

func TestExec(t *testing.T) {
	for _, tt := range []struct {
		line, name                string
		compose, tty, interactive bool
	}{
		{`exec app printf '%s' 'x y'`, "app", false, false, false},
		{`exec -it app printf "%s" x\ y`, "app", false, true, true},
		{`compose -p demo exec service printf %s 'x y'`, "service", true, true, true},
		{`compose -f app/compose.yml exec -T db printf %s 'x y'`, "db", true, false, false},
		{`compose exec -Ti db printf %s 'x y'`, "", true, false, false},
		{`exec -i db printf %s 'x y'`, "db", false, false, true},
	} {
		var c Config
		if why := c.ParseLaunch([]byte(tt.line)); why != "" {
			t.Fatal(tt.line, why)
		}
		var e Exec
		why := e.Parse(c.Project.Exec, tt.compose)
		if tt.name == "" && why != "" {
			continue
		}
		if why != "" || string(e.Name) != tt.name || e.Interactive != tt.interactive || e.TTY != tt.tty || e.Count != 3 || string(e.Args[0]) != "printf" || string(e.Args[2]) != "x y" {
			t.Errorf("%q: %s %+v", tt.line, why, e)
		}
	}
	for _, bad := range []string{"", "server", "-x server true", "./service cmd", `db ''`, `db sh "missing`} {
		var e Exec
		if e.Parse([]byte(bad), true) == "" {
			t.Errorf("accepted %q", bad)
		}
	}
}
