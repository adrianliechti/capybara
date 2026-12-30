package shell

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseMole(t *testing.T) {
	token := strings.Repeat("0a", 32)
	for line, want := range map[string]bool{
		"":                                       true,
		"leave":                                  true,
		"join https://mole.example.com " + token: true,
		"join https://mole.example.com:8443 " + token + " /ca.pem": true,
		"ports":                                 true,
		"ports off":                             true,
		"ports 8080":                            true,
		"ports 8080=My shop,5432":               true,
		"ports 65535=a=b":                       true,
		"ports 0":                               false,
		"ports 080":                             false,
		"ports 65536":                           false,
		"ports 123456":                          false,
		"ports 8080,":                           false,
		"ports ,8080":                           false,
		"ports 8080=":                           false,
		"ports 8080= x":                         false,
		"ports 8080 5432":                       false,
		"ports 80,81,80":                        false,
		"ports x":                               false,
		"ports 80=\x01":                         false,
		"ports 80=" + strings.Repeat("a", 65):   false,
		"leave now":                             false,
		"on":                                    false,
		"join":                                  false,
		"join https://mole.example.com":         false,
		"join https:// " + token:                false,
		"join http://mole.example.com " + token: false,
		"join https://mole.example.com " + token[1:]:         false,
		"join https://mole.example.com G" + token[1:]:        false,
		"join https://mole.example.com " + token + " ca.pem": false,
		"join https://mole.example.com " + token + " /a b":   false,
	} {
		if _, ok := ParseMole([]byte(line)); ok != want {
			t.Errorf("%q: %v", line, ok)
		}
		if got := SystemCommand([]byte("mole " + line)); got != want {
			t.Errorf("system mole %q: %v", line, got)
		}
	}
	c, _ := ParseMole([]byte("join https://m.example " + token + "  /ca.pem"))
	if string(c.Rest) != "https://m.example "+token+"  /ca.pem" {
		t.Errorf("%q", c.Rest)
	}
	list := []string{}
	for i := range 33 {
		list = append(list, strconv.Itoa(i+1))
	}
	for n, want := range map[int]bool{32: true, 33: false} {
		if _, ok := ParseMole([]byte("ports " + strings.Join(list[:n], ","))); ok != want {
			t.Errorf("%d ports: %v", n, ok)
		}
	}
}
