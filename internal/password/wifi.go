package password

import (
	"bufio"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/adrianliechti/capybara/internal/wifi"
)

// Wireless is the state of the Wi-Fi adapter. Names are in hexadecimal, since
// they can have any bytes.
type Wireless struct {
	Found    bool             `json:"found"`
	Ready    bool             `json:"ready"`
	Wired    bool             `json:"wired"` // a cable is there, which goes first
	Carries  bool             `json:"carries"`
	Scanning bool             `json:"scanning"`
	State    string           `json:"state"`
	Problem  string           `json:"problem"`
	Saved    string           `json:"saved"`
	Networks []WirelessAround `json:"networks"`
}

type WirelessAround struct {
	Name      string `json:"name"`
	Loss      int    `json:"loss"`
	Open      bool   `json:"open"`
	Supported bool   `json:"supported"`
}

const (
	pause      = 200 * time.Millisecond
	askNetwork = "Its number or name, or Enter to do this later: "
	askKey     = "Password of the network: "
)

// Wifi asks for a network, unless there is a name, and for its password. The
// kernel keeps a key that only works for this network, not the password.
func Wifi(in io.Reader, out io.Writer, m Machine, name string) error {
	t := &talk{in: bufio.NewReader(in), out: out, m: m}
	err := t.join(name)
	if err == errLater || err == errNews {
		t.say("\n")
		return nil
	}
	return err
}

// offer is a part of the first start, if nothing else gives a network.
func (t *talk) offer() error {
	if t.m.Wifi == nil {
		return nil
	}
	w, err := t.m.Wifi()
	for i := 0; i < 25 && err == nil && w.Found && !w.Ready && w.Problem == ""; i++ {
		time.Sleep(pause) // it takes a second to start
		w, err = t.m.Wifi()
	}
	if err != nil || !w.Ready || w.Wired || w.Saved != "" {
		return err
	}
	if err = t.join(""); err == errLater {
		t.say("The command wifi join does this later.\n\n")
		return nil
	}
	return err
}

func (t *talk) wifiCommand(line string) error {
	out, err := t.m.Run(line)
	if err == nil && out != "" {
		return errors.New(strings.TrimPrefix(strings.TrimSpace(out), "error: "))
	}
	return err
}

// around waits for the end of a search, and returns each name once.
func (t *talk) around() ([]WirelessAround, error) {
	if err := t.wifiCommand("wifi look"); err != nil {
		return nil, err
	}
	for range 40 {
		w, err := t.m.Wifi()
		if err != nil {
			return nil, err
		}
		if !w.Ready {
			return nil, errors.New("the adapter is unavailable")
		}
		if w.Scanning {
			time.Sleep(pause)
			continue
		}
		var list []WirelessAround
		for _, n := range w.Networks {
			if n.Name == "" || !n.Supported {
				continue
			}
			// Prefer a protected network to an open one of the same name,
			// even if the open network has a stronger signal.
			i := slices.IndexFunc(list, func(o WirelessAround) bool { return o.Name == n.Name })
			if i < 0 {
				list = append(list, n)
			} else if list[i].Open && !n.Open || list[i].Open == n.Open && n.Loss < list[i].Loss {
				list[i] = n
			}
		}
		slices.SortStableFunc(list, func(a, b WirelessAround) int { return a.Loss - b.Loss })
		return list, nil
	}
	return nil, errors.New("the adapter does not answer")
}

func (t *talk) join(name string) error {
	const longName = "A Wi-Fi name can have up to 32 bytes."
	if len(name) > wifi.MaxName {
		return errors.New(longName)
	}
	t.say("\nLooking for Wi-Fi networks...\n")
	list, err := t.around()
	if err != nil {
		return err
	}
	if name == "" {
		for i, n := range list {
			protection := ""
			if n.Open {
				protection = "  (open)"
			}
			t.say("  %d  %s%s\n", i+1, readable(n.Name), protection)
		}
		if len(list) == 0 {
			t.say("There are none that this machine can use.\n")
		}
		for name == "" {
			text, err := t.line(askNetwork, false)
			if err != nil {
				return err
			}
			if text = strings.TrimSpace(text); text == "" {
				return errLater
			}
			name = text
			if n, err := strconv.Atoi(text); err == nil && n >= 1 && n <= len(list) {
				b, _ := hex.DecodeString(list[n-1].Name)
				name = string(b)
			}
			if len(name) > wifi.MaxName {
				t.say("%s\n", longName)
				name = ""
			}
		}
	}
	id := hex.EncodeToString([]byte(name))
	open := slices.ContainsFunc(list, func(n WirelessAround) bool { return n.Name == id && n.Open })
	for {
		secret := "open"
		if !open {
			text, err := t.line(askKey, true)
			if err != nil {
				return err
			}
			if text == "" {
				return errLater
			}
			key, ok := wifi.NewKey([]byte(text), []byte(name))
			if !ok {
				t.say("The Wi-Fi password must have 8 to 63 bytes.\n")
				continue
			}
			secret = hex.EncodeToString(key[:])
		}
		if err := t.wifiCommand("wifi set " + id + " " + secret); err != nil {
			return err
		}
		w, err := t.connected()
		if err != nil {
			return err
		}
		switch {
		case w.State == "up":
			t.say("Connected.\n\n")
			return nil
		case w.Wired:
			t.say("Saved. Wi-Fi begins when there is no network cable.\n\n")
			return nil
		case w.Problem == "":
			t.say("There is no answer yet. The machine goes on trying. See wifi.\n\n")
			return nil
		}
		t.say("It does not work: %s\n", w.Problem)
		if open {
			return nil
		}
	}
}

// connected waits until it works, or for the first problem.
func (t *talk) connected() (w Wireless, err error) {
	t.say("Connecting...\n")
	for range 100 {
		if w, err = t.m.Wifi(); err != nil || w.State == "up" || w.Wired || w.Problem != "" {
			break
		}
		if !w.Ready {
			return w, errors.New("the adapter is unavailable")
		}
		time.Sleep(pause)
	}
	return w, err
}

// readable leaves out what a terminal could take for a command.
func readable(id string) string {
	b, _ := hex.DecodeString(id)
	var s strings.Builder
	wifi.PrintName(b, func(ch byte) { s.WriteByte(ch) })
	return s.String()
}
