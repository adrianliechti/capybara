package fs

import "testing"

func TestSettings(t *testing.T) {
	v, _ := large(t, 8)
	has := func(name, content string) {
		t.Helper()
		b, err := v.Read([]byte(name))
		if content == "" && err != NotFound || content != "" && (err != OK || string(b) != content) {
			t.Fatalf("%s: %q %v, want %q", name, b, err, content)
		}
	}
	put := func(name, content string) { t.Helper(); want(t, v.Write([]byte(name), []byte(content), false), OK) }

	want(t, v.MoveSettings(), OK)
	if _, err := v.Stat([]byte(Etc)); err != NotFound {
		t.Fatal("an empty disk has /etc")
	}
	for _, s := range oldSettings {
		put(s.old, "1 "+s.old)
	}
	put("notes", "mine")
	want(t, v.MoveSettings(), OK)
	for _, s := range oldSettings {
		has(s.old, "")
		has(s.now, "1 "+s.old)
	}
	has("notes", "mine")
	changes := v.Revision()
	want(t, v.MoveSettings(), OK)
	if v.Revision() != changes {
		t.Fatal("wrote again")
	}
	want(t, v.SaveSetting([]byte(PasswordFile), []byte("2")), OK)
	has(PasswordFile, "2")
	want(t, v.SaveSetting([]byte(MolePorts), []byte("22")), OK)
	has(MolePorts, "22")

	// An old file that is there again is newer.
	put("password", "3")
	want(t, v.MoveSettings(), OK)
	has(PasswordFile, "3")
	has("password", "")

	// A file that somebody has called etc stops the move and loses nothing.
	v, _ = large(t, 8)
	put("etc", "mine")
	put("password", "1")
	if v.MoveSettings() == OK {
		t.Fatal("moved")
	}
	has("password", "1")
	has("etc", "mine")

	for path, is := range map[string]bool{"etc": true, "etc/ssh/mode": true, "etcetera": false, "site/etc": false, "": false} {
		if Setting([]byte(path)) != is {
			t.Error(path)
		}
	}
}
