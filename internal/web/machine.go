package web

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/netip"
	"strings"
	"time"

	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/password"
	"golang.org/x/crypto/ssh"
)

const (
	updateFile = "/update/capybara.update" // see internal/update/file.go
	keysFile   = "/.ssh/authorized_keys"
	maxKeys    = 64 << 10
)

// key is one that may sign in over SSH.
type key struct {
	Type    string `json:"type"`
	Comment string `json:"comment"`
	Print   string `json:"print"`
	Ignored bool   `json:"ignored,omitempty"` // it has options, see internal/sshd/auth.go
}

func (s *Server) showSystem(w http.ResponseWriter) error {
	versions, err := s.sys.Update()
	if err != nil {
		return err
	}
	remote, err := s.sys.Run("ssh")
	if err != nil {
		return refuse(http.StatusConflict, "%s", plain(remote, err))
	}
	events, err := s.sys.Run("logs")
	if err != nil {
		return refuse(http.StatusConflict, "%s", plain(events, err))
	}
	text, err := s.keys()
	if err != nil {
		return err
	}
	list := []key{}
	for line := range bytes.Lines(text) {
		if k, print := parseKey(line); k != nil {
			list = append(list, key{Type: k.key.Type(), Comment: k.comment, Print: print, Ignored: k.options})
		}
	}
	return writeJSON(w, map[string]any{
		"update": versions, "ssh": !strings.Contains(remote, " are off."), "keys": list,
		"events": strings.Split(strings.TrimSpace(events), "\n"), "sessions": s.sessions.count(time.Now()),
	})
}

// showCrash is not left to the shell: Zsh does not see this file.
func (s *Server) showCrash(w http.ResponseWriter) error {
	out, err := s.sys.Run("cat /crash.log")
	if err != nil {
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, err = io.WriteString(w, out)
	return err
}

type parsedKey struct {
	key     ssh.PublicKey
	comment string
	options bool
}

func parseKey(line []byte) (*parsedKey, string) {
	k, comment, options, _, err := ssh.ParseAuthorizedKey(line)
	if err != nil {
		return nil, ""
	}
	_, cert := k.(*ssh.Certificate)
	return &parsedKey{k, comment, cert || len(options) != 0}, ssh.FingerprintSHA256(k)
}

func (s *Server) keys() ([]byte, error) {
	b, err := s.sys.Files.ReadFile(keysFile, maxKeys)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, explain(err)
}

func (s *Server) addKey(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Key string }
	if err := readJSON(w, r, 32<<10, &in); err != nil {
		return err
	}
	line := strings.TrimSpace(in.Key)
	if strings.Contains(line, "PRIVATE KEY") {
		return refuse(http.StatusBadRequest, "That is the private key. Keep it to yourself, and take the file that ends with .pub.")
	}
	k, print := parseKey([]byte(line))
	if k == nil || k.options || strings.ContainsAny(line, "\r\n") {
		return refuse(http.StatusBadRequest, "That is no public key. It is one line, such as ssh-ed25519 AAAA\u2026 name.")
	}
	s.edit.Lock()
	defer s.edit.Unlock()
	old, err := s.keys()
	if err != nil {
		return err
	}
	for other := range bytes.Lines(old) {
		if k, p := parseKey(other); k != nil && !k.options && p == print {
			return refuse(http.StatusConflict, "This key is there already.")
		}
	}
	if len(old) != 0 && old[len(old)-1] != '\n' {
		old = append(old, '\n')
	}
	if len(old)+len(line)+1 > maxKeys {
		return refuse(http.StatusRequestEntityTooLarge, "There is no room for more keys.")
	}
	if err := s.makeFolders("/.ssh"); err != nil {
		return err
	}
	return explain(s.sys.Files.Update(keysFile, append(old, line+"\n"...), false))
}

func (s *Server) removeKey(r *http.Request) error {
	s.edit.Lock()
	defer s.edit.Unlock()
	old, err := s.keys()
	if err != nil {
		return err
	}
	print, left, found := r.URL.Query().Get("print"), []byte{}, false
	for line := range bytes.Lines(old) {
		if k, p := parseKey(line); k != nil && p == print {
			found = true
		} else {
			left = append(left, line...)
		}
	}
	if !found {
		return refuse(http.StatusNotFound, "This key is gone already.")
	}
	return explain(s.sys.Files.Update(keysFile, left, false))
}

// changePassword needs the old one, because a browser can stay open without
// its owner. All other sessions end, here and over SSH.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, id string) error {
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return err
	}
	var in struct{ Old, New string }
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	if err := password.Valid(in.New); err != nil {
		return refuse(http.StatusBadRequest, "The new password cannot be used: %s.", err)
	}
	if !s.guesses.Allow(from.Addr(), time.Now(), func() bool { return s.sys.Password(in.Old) }) {
		return refuse(http.StatusForbidden, "That is not the current password. After ten wrong ones, wait a few seconds before each try.")
	}
	if err := s.sys.SetPassword(in.New); err != nil {
		return refuse(http.StatusConflict, "%s", plain(err.Error(), nil))
	}
	s.endOthers(id)
	return nil
}

func (s *Server) endOthers(id string) {
	s.sessions.only(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.terminals {
		if t.session != id {
			t.stop()
		}
	}
}

func (s *Server) changeAccess(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Service string
		On      bool
	}
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	switch {
	case in.Service == "ssh":
		line := "ssh off"
		if in.On {
			line = "ssh on"
		}
		if out, err := s.sys.Run(line); err != nil {
			return refuse(http.StatusConflict, "%s", plain(out, err))
		}
		return nil
	case in.Service == "web" && !in.On:
		// This ends the console itself, so the answer goes first.
		time.AfterFunc(soon, func() { s.sys.Run("web off") })
		return nil
	}
	return refuse(http.StatusNotFound, "There is no such service.")
}

const soon = 300 * time.Millisecond

func (s *Server) staged() bool {
	e, err := s.sys.Files.Stat(updateFile)
	return err == nil && !e.Directory
}

// takeUpdate keeps a package only if it is one for this machine.
func (s *Server) takeUpdate(r *http.Request) error {
	s.edit.Lock()
	defer s.edit.Unlock()
	if err := s.makeFolders("/update"); err != nil {
		return err
	}
	if err := s.store(r, updateFile, true); err != nil {
		return err
	}
	out, err := s.sys.Run("update check")
	if err != nil || !strings.HasPrefix(out, "Verified ") {
		s.sys.Files(disk.HostUnlink, updateFile, 0, nil)
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	return nil
}

func (s *Server) changePower(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Action string }
	if err := readJSON(w, r, 4<<10, &in); err != nil {
		return err
	}
	line, ok := map[string]string{"install": "reboot", "restart": "reboot", "switch": "update switch", "off": "poweroff"}[in.Action]
	if !ok {
		return refuse(http.StatusNotFound, "There is no such action.")
	}
	// The kernel installs what is there at any restart that somebody asks for.
	if staged := s.staged(); in.Action == "restart" && staged {
		return refuse(http.StatusConflict, "An update is ready. Install it, or remove it first.")
	} else if in.Action == "install" && !staged {
		return refuse(http.StatusConflict, "There is no update to install.")
	}
	if out, err := s.sys.Run(line); err != nil {
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	return nil
}
