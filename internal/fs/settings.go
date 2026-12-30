package fs

import "unsafe"

// The machine's own settings and keys are below /etc of the main disk. What
// Zsh shows in /etc comes from the kernel, not from there.
const (
	Etc = "etc"

	PasswordFile = "etc/password"
	KeyboardFile = "etc/keyboard" // the name of the layout
	HostnameFile = "etc/hostname"
	CloudFile    = "etc/cloud.id" // the serial number of the server that is set up
	WifiKey      = "etc/wifi.key" // the saved network and its key

	SSHKey   = "etc/ssh/key"
	SSHPrint = "etc/ssh/fingerprint"
	SSHMode  = "etc/ssh/mode" // on or off, persists across restarts

	WebKey   = "etc/web/key"
	WebCert  = "etc/web/cert"
	WebPrint = "etc/web/fingerprint"
	WebMode  = "etc/web/mode"

	MoleConf  = "etc/mole/conf" // completes an enrollment
	MoleCA    = "etc/mole/ca"
	MoleKey   = "etc/mole/key"
	MoleCert  = "etc/mole/cert"
	MolePorts = "etc/mole/ports" // that tunnels may use
	MoleJoin  = "etc/mole/join"  // the token, until it is used
)

// Before 2027 the settings were in the root of the disk.
var oldSettings = [...]struct{ old, now string }{
	{"password", PasswordFile},
	{"keyboard", KeyboardFile},
	{"hostname", HostnameFile},
	{"cloud.id", CloudFile},
	{"wifi.key", WifiKey},
	{"ssh.key", SSHKey},
	{"ssh.print", SSHPrint},
	{"ssh.mode", SSHMode},
	{"web.key", WebKey},
	{"web.cert", WebCert},
	{"web.print", WebPrint},
	{"web.mode", WebMode},
}

// raw does not allocate, which the kernel cannot.
func raw(name string) []byte { return unsafe.Slice(unsafe.StringData(name), len(name)) }

// Setting tells whether a path on the main disk is /etc or below it.
func Setting(path []byte) bool {
	return len(path) >= len(Etc) && string(path[:len(Etc)]) == Etc && (len(path) == len(Etc) || path[len(Etc)] == '/')
}

// Secret is for the settings that not even the local console shows.
func Secret(path []byte) bool {
	switch string(path) {
	case SSHKey, WebKey, WifiKey, MoleKey, MoleJoin:
		return true
	}
	return false
}

// SaveSetting writes a file below /etc, with its directories.
func (v *Volume) SaveSetting(path, src []byte) Result {
	if err := v.settingDirs(path); err != OK {
		return err
	}
	return v.Write(path, src, false)
}

func (v *Volume) settingDirs(path []byte) Result {
	for i, c := range path {
		if c != '/' {
			continue
		}
		if err := v.MakeDirectory(path[:i]); err != OK && err != Exists {
			return err
		}
	}
	return OK
}

// MoveSettings brings the settings of an older version to /etc. Each file moves
// at once or stays, so the next start can go on with the rest.
func (v *Volume) MoveSettings() Result {
	for i := range oldSettings {
		s := &oldSettings[i]
		old, now := raw(s.old), raw(s.now)
		if f, err := v.Stat(old); err != OK || f.Directory {
			continue
		}
		if err := v.settingDirs(now); err != OK {
			return err
		}
		if err := v.ReplaceFile(old, now); err != OK {
			return err
		}
	}
	return OK
}
