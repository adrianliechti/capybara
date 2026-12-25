package guest

import "testing"

func TestRegistryLoginOptions(t *testing.T) {
	var c Config
	for _, cmd := range []string{"login", "login -u user", "login localhost:4321 --username=admin --password-stdin", "logout", "logout private.example.org"} {
		if err := c.ParseLaunch([]byte(cmd)); err != "" || c.Login.Action == nil || c.Detach || c.Run != nil {
			t.Error(cmd, err)
		}
	}
	for _, cmd := range []string{"login --password-stdin", "login -p test", "login --password=test", "login --username", "logout -u test", "login a b", "login -u a -u b"} {
		if c.ParseLaunch([]byte(cmd)) == "" {
			t.Error(cmd)
		}
	}
}
