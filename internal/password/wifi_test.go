package password

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/wifi"
)

func TestWifi(t *testing.T) {
	id := func(s string) string { return hex.EncodeToString([]byte(s)) }
	around := []WirelessAround{{Name: id("Home"), Loss: 15, Supported: true, Open: true}, {Name: id("Far"), Loss: 80, Supported: true}, {Name: id("Home"), Loss: 50, Supported: true},
		{Name: id("Home"), Loss: 70, Supported: true}, {Name: id("Café"), Loss: 60, Open: true, Supported: true}, {Name: id("Old"), Loss: 40}}
	key, _ := wifi.NewKey([]byte("right password"), []byte("Home"))
	good := "wifi set " + id("Home") + " " + hex.EncodeToString(key[:])
	for _, c := range []struct{ name, network, typed, want, says string }{
		{"number", "", "1\nright password\n", good, "Connected."},
		{"name", "Home", "right password\n", good, "Connected."},
		{"again", "Home", "short\nwrong password\nright password\n", good, "It does not work"},
		{"open", "", "2\n", "wifi set " + id("Café") + " open", "(open)"},
		{"utf8", "", "Café\n", "wifi set " + id("Café") + " open", askNetwork + "Café"},
		{"long name", "", strings.Repeat("a", 33) + "\n1\nright password\n", good, "32 bytes"},
		{"later", "", "\n", "", "3  Far"},
	} {
		t.Run(c.name, func(t *testing.T) {
			last := ""
			m := Machine{
				Run: func(line string) (string, error) {
					if strings.HasPrefix(line, "wifi set ") {
						last = line
					}
					return "", nil
				},
				Wifi: func() (Wireless, error) {
					w := Wireless{Ready: true, Networks: around}
					if last == c.want && last != "" {
						w.State = "up"
					} else if last != "" {
						w.Problem = "no agreement on a key. Is the password right?"
					}
					return w, nil
				},
			}
			var out bytes.Buffer
			if err := Wifi(strings.NewReader(c.typed), &out, m, c.network); err != nil {
				t.Fatal(err)
			}
			if last != c.want || !strings.Contains(out.String(), c.says) {
				t.Errorf("%q\n%s", last, &out)
			}
			if strings.Contains(out.String(), "right password") {
				t.Error("the password is on the screen")
			}
		})
	}
}

func TestWifiUnavailableDuringSetup(t *testing.T) {
	k := &kernel{files: map[string]string{}}
	m := Machine{
		Run:      k.run,
		Keyboard: func() (Keyboard, error) { return k.board, nil },
		Wifi: func() (Wireless, error) {
			if k.lines[len(k.lines)-1] == "wifi look" {
				return Wireless{}, nil // unplugged after the offer
			}
			return Wireless{Ready: true, Found: true}, nil
		},
	}
	var out bytes.Buffer
	if err := Ask(strings.NewReader("correct horse\ncorrect horse\n"), &out, m, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Wi-Fi setup failed") || !Check(k.files[File], "correct horse") {
		t.Fatal(out.String())
	}
}
