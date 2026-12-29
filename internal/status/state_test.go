package status

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/fs"
)

const uuid = "12345678-abcd-1234-1234-123456789012"

func sample(t *testing.T) Source {
	t.Helper()
	return Source{
		State: func(what int) ([]byte, error) {
			switch what {
			case stateMachine:
				return []byte(`{
					"name":"host","arch":"arm64","cpus":4,"memory":1073741824,"memory_free":536870912,
					"bundled":["timmy","mola"],"network":{"name":"virtio","address":167772687,"mask":4294967040,"gateway":167772674,"mac":1},
					"clock":{"synced":true,"server_address":167772674},"drives":[{"name":"sd","main":true,"mount":"/"}],
					"recovery":{"log":901,"row":1,"held":false,"watchdog":true},
					"processes":[{"id":1,"name":"sshd","service":true},{"id":2,"name":"shop","ran":1300,"memory":3145728,
						"ports":[{"host":53,"guest":5353,"ip":2130706433,"udp":true,"service":"dns"}],
						"services":[{"name":"dns","state":"running"}]}],
					"waiting":[{"name":"wait","in":3,"restarts":1,"last":"panic"}],
					"files":[{"name":"shop"},{"name":"offline"},{"name":"bad"}],"logs":["offline"]
				}`), nil
			case stateVolumes:
				return []byte(`{"disks":[{"disk":"","volumes":[{"name":"program","image":true},{"name":"data","user":"sshd"}]},
					{"disk":"archive","uuid":"` + uuid + `","volumes":[{"name":"data","user":"shop"}]}]}`), nil
			default:
				t.Fatal(what)
				return nil, nil
			}
		},
		Files: func(op uintptr, name string, offset uint64, b []byte) (int, error) {
			if op != fs.HostRead || offset != 0 {
				t.Fatal(op, name, offset)
			}
			switch name {
			case "/shop.vm":
				return copy(b, "run=nginx env=TOKEN=redacted arg=redacted mount=/mnt/by-uuid/"+uuid+"/.volumes/data:/srv"), nil
			case "/offline.vm":
				return copy(b, "image=program disk=/.volumes/data guest=native files=home grow=on console=on restart=always"), nil
			case "/bad.vm":
				return copy(b, "unexpected"), nil
			}
			t.Fatal(name)
			return 0, nil
		},
		Update: func() (any, error) { return map[string]bool{"staged": true}, nil },
	}
}

func TestReports(t *testing.T) {
	s := sample(t)
	read := func(name string, dst any) {
		t.Helper()
		out, err := s.Report(name, true)
		if err != nil || !strings.HasSuffix(out, "\n") || strings.Contains(out, "redacted") || strings.Contains(out, "sshd") {
			t.Fatalf("%s: %q %v", name, out, err)
		}
		if err := json.Unmarshal([]byte(out), dst); err != nil {
			t.Fatal(err)
		}
	}
	var host Machine
	read("machine", &host)
	if host.Network.Address != "10.0.2.15" || host.Network.Gateway != "10.0.2.2" || host.Network.Bits != 24 ||
		host.Network.MAC != "00:00:00:00:00:01" || host.Clock.Source != "server" || host.Clock.Server != "10.0.2.2" || host.CrashLog != 901 || !host.Watchdog || len(host.Bundled) != 2 {
		t.Fatal(host)
	}
	var drives []Drive
	read("disk", &drives)
	if len(drives) != 1 || !drives[0].Main || drives[0].Mount != "/" {
		t.Fatal(drives)
	}
	var list []Guest
	read("guests", &list)
	if len(list) != 4 || list[0].Name != "bad" || list[0].Problem == "" || !list[1].Log || list[1].State != "off" || list[2].State != "running" || list[3].State != "waiting" || list[3].StartsIn != 3 {
		t.Fatal(list)
	}
	shop := list[2]
	if v := list[1].Settings; v == nil || !v.Console || !v.Grow || !v.Restart || !v.RestartAlways {
		t.Fatal(list[1])
	}
	if shop.Problem != "" || shop.Settings == nil || shop.Settings.Run != "nginx" || len(shop.Ports) != 1 || shop.Ports[0].IP != "127.0.0.1" || shop.Ports[0].Protocol != "udp" || shop.Ports[0].Service != "dns" {
		t.Fatal(shop)
	}
	if out, err := s.Report("guests", false); err != nil || !strings.Contains(out, "dns") || !strings.Contains(out, "waiting (3 s)") || strings.Contains(out, "mola") {
		t.Fatal(out, err)
	}
	var disks []DiskVolumes
	read("volume", &disks)
	if len(disks) != 2 || len(disks[0].Volumes) != 2 || len(disks[1].Volumes) != 1 {
		t.Fatal(disks)
	}
	local, secondary := disks[0].Volumes, disks[1].Volumes[0]
	if local[0].Name != "data" || !local[0].Copied || !slices.Equal(local[0].Needed, []string{"offline"}) || !slices.Equal(local[1].Needed, []string{"offline"}) ||
		secondary.Name != "/mnt/archive/.volumes/data" || !slices.Equal(secondary.Needed, []string{"shop"}) {
		t.Fatal(disks)
	}
	disks[1].DuplicateUUID = true
	if shop.Settings.needs(disks[1], &secondary) {
		t.Fatal("ambiguous UUID")
	}
	var update map[string]bool
	read("update", &update)
	if !update["staged"] {
		t.Fatal(update)
	}
}

func TestUnavailableState(t *testing.T) {
	s := sample(t)
	s.State = func(int) ([]byte, error) { return []byte("{}"), nil }
	if got, err := s.Report("guests", true); err != nil || got != "[]\n" {
		t.Fatal(got, err)
	}
	s.State = func(int) ([]byte, error) { return []byte("{"), nil }
	if _, err := s.Report("machine", true); err == nil {
		t.Fatal("accepted a truncated snapshot")
	}
	problem := errors.New("no snapshot")
	s.State = func(int) ([]byte, error) { return nil, problem }
	s.Update = func() (any, error) { return nil, problem }
	for _, cmd := range []string{"machine", "guests", "volume", "disk", "update"} {
		if _, err := s.Report(cmd, true); !errors.Is(err, problem) {
			t.Fatal(cmd, err)
		}
	}
}
