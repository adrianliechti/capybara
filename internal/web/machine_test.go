package web

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func newKey(t *testing.T) (string, string) {
	t.Helper()
	public, _, _ := ed25519.GenerateKey(rand.Reader)
	k, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), ssh.FingerprintSHA256(k)
}

func TestKeys(t *testing.T) {
	c, f, m := withFiles(t)
	f.reply = "SSH and SFTP are off. Start them with ssh on.\n"
	add := func(line string) int {
		code, _, _ := c.do("POST", "/api/key", body(map[string]string{"key": line}))
		return code
	}
	one, print := newKey(t)
	two, _ := newKey(t)
	if add(one+" laptop") != 200 || string(m["/.ssh/authorized_keys"]) != one+" laptop\n" {
		t.Fatal(m)
	}
	// What somebody else wrote stays as it is, also without a last newline.
	m["/.ssh/authorized_keys"] = []byte("# ours\n" + one + " laptop\nfrom=\"10.0.0.1\" " + two)
	before := string(m["/.ssh/authorized_keys"])
	for _, bad := range []string{one, "", "ssh-ed25519", "-----BEGIN OPENSSH PRIVATE KEY-----", `command="x" ` + two, two + "\n" + two} {
		if code := add(bad); code < 400 || string(m["/.ssh/authorized_keys"]) != before {
			t.Error("took", bad, code)
		}
	}
	if add(two+" desk") != 200 || string(m["/.ssh/authorized_keys"]) != before+"\n"+two+" desk\n" {
		t.Fatalf("%q", m["/.ssh/authorized_keys"])
	}
	_, out, _ := c.do("GET", "/api/system", "")
	var v struct {
		SSH  bool
		Keys []key
	}
	if json.Unmarshal([]byte(out), &v) != nil || v.SSH || len(v.Keys) != 3 || v.Keys[0].Print != print || v.Keys[0].Comment != "laptop" || v.Keys[0].Ignored || !v.Keys[1].Ignored {
		t.Fatal(out)
	}
	if code, _, _ := c.do("DELETE", "/api/key?print="+url.QueryEscape(print), ""); code != 200 || strings.Contains(string(m["/.ssh/authorized_keys"]), "laptop") || !strings.Contains(string(m["/.ssh/authorized_keys"]), "# ours\n") {
		t.Fatal(code, string(m["/.ssh/authorized_keys"]))
	}
	if code, _, _ := c.do("DELETE", "/api/key?print="+url.QueryEscape(print), ""); code != 404 {
		t.Fatal(code)
	}
}

func TestPassword(t *testing.T) {
	c, f, _ := withFiles(t)
	other := &client{t: t, url: c.url}
	other.logIn()
	change := func(old, text string) int {
		code, _, _ := c.do("POST", "/api/password", body(map[string]string{"old": old, "new": text}))
		return code
	}
	if change("wrong", "long enough") != 403 || change("right", "short") != 400 || f.password != "right" {
		t.Fatal("changed the password", f.password)
	}
	if change("right", "long enough") != 200 || f.password != "long enough" {
		t.Fatal(f.password)
	}
	if code, _, _ := c.do("GET", "/api/live", ""); code != 200 {
		t.Fatal("ended the session that changed it", code)
	}
	if code, _, _ := other.do("GET", "/api/live", ""); code != 401 {
		t.Fatal("a session of the old password goes on", code)
	}
}

func TestUpdateAndPower(t *testing.T) {
	c, f, m := withFiles(t)
	call := func(method, path, text string) int {
		f.lines = nil
		code, _, _ := c.do(method, "/api/"+path, text)
		return code
	}
	f.reply = "Verified two for pi\n"
	if call("POST", "power", `{"action":"install"}`) != 409 || len(f.lines) != 0 {
		t.Fatal("installed nothing", f.lines)
	}
	if call("PUT", "update", "package") != 200 || string(m[updateFile]) != "package" || f.lines[0] != "update check" {
		t.Fatal(m, f.lines)
	}
	if call("POST", "power", `{"action":"restart"}`) != 409 || len(f.lines) != 0 {
		t.Fatal("a restart would install the update", f.lines)
	}
	if call("POST", "power", `{"action":"install"}`) != 200 || f.lines[0] != "reboot" {
		t.Fatal(f.lines)
	}
	f.reply = "error: the checksum is wrong\n"
	if call("PUT", "update", "damaged") != 409 {
		t.Fatal("took a bad package")
	}
	if _, there := m[updateFile]; there {
		t.Fatal("kept a bad package")
	}
	for action, line := range map[string]string{"restart": "reboot", "switch": "update switch", "off": "poweroff"} {
		if call("POST", "power", `{"action":"`+action+`"}`) != 200 || f.lines[0] != line {
			t.Error(action, f.lines)
		}
	}
	if call("POST", "power", `{"action":"format"}`) != 404 {
		t.Error("unknown action")
	}
	f.reply = "panic\n"
	if _, out, _ := c.do("GET", "/api/crash", ""); out != "panic\n" || f.lines[len(f.lines)-1] != "cat /crash.log" {
		t.Error(out, f.lines)
	}
	if call("POST", "access", `{"service":"ssh","on":true}`) != 200 || f.lines[0] != "ssh on" {
		t.Error(f.lines)
	}
}
