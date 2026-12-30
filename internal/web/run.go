package web

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/adrianliechti/capybara/internal/files"
	disk "github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/shell"
)

func readJSON(w http.ResponseWriter, r *http.Request, limit int64, in any) error {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(in); err != nil {
		return refuse(http.StatusBadRequest, "The request is not valid.")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(v)
}

type newVolume struct {
	Name string `json:"name"`
	MiB  int    `json:"mib"`
}

// quiet runs a command that says nothing if it works.
func (s *Server) quiet(line string) error {
	if out, err := s.sys.Run(line); err != nil || strings.TrimSpace(out) != "" {
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	return nil
}

// launch runs a command that starts a process.
func (s *Server) launch(line string) error {
	if len(line) > shell.MaxLine {
		return refuse(http.StatusBadRequest, "That is too long for a command.")
	}
	out, err := s.sys.Run(line)
	if err != nil || !strings.HasPrefix(out, "Started process ") && !strings.HasPrefix(out, "Detached process ") {
		return refuse(http.StatusConflict, "%s", plain(out, err))
	}
	return nil
}

func parse(name, text string) (*guest.Config, error) {
	if !guest.InstanceName([]byte(name)) || name == "webd" {
		return nil, refuse(http.StatusBadRequest, "A name has 1 to 45 letters, digits, dots, dashes or underscores, and is no number.")
	}
	var c guest.Config
	if why := c.Parse([]byte(text)); why != "" {
		return nil, refuse(http.StatusBadRequest, "%s", plain(why, nil))
	}
	return &c, nil
}

// runNew saves the settings of a new workload, makes the volumes that it is to
// have and starts it. If it cannot start, nothing of that remains.
func (s *Server) runNew(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name    string
		Text    string
		Volumes []newVolume
		Once    bool // save nothing
	}
	if err := readJSON(w, r, 16<<10, &in); err != nil {
		return err
	}
	c, err := parse(in.Name, in.Text)
	if err != nil {
		return err
	}
	live, err := s.sys.Live()
	if err != nil {
		return err
	}
	for _, g := range live.Guests {
		if g.Name == in.Name {
			return refuse(http.StatusConflict, "There already is a workload %s. Choose another name.", in.Name)
		}
	}
	var line string
	if in.Once {
		if line, err = once(in.Name, in.Text, c); err != nil {
			return err
		}
	}
	defer s.changed()
	var undo []func()
	defer func() {
		for _, f := range slices.Backward(undo) {
			f()
		}
	}()
	for _, v := range in.Volumes {
		if !c.HasDisk([]byte(v.Name)) && string(c.Files) != v.Name {
			return refuse(http.StatusBadRequest, "The settings do not name the volume %s.", v.Name)
		}
		if err := s.createVolume(v); err != nil {
			return err
		}
		undo = append(undo, func() { s.sys.Run("volume rm " + v.Name) })
	}
	if line == "" {
		file := "/" + in.Name + guest.Suffix
		if err := s.sys.Files.Update(file, []byte(in.Text), true); err != nil {
			return explain(err)
		}
		undo = append(undo, func() { s.sys.Files(disk.HostUnlink, file, 0, nil) })
		line = "start " + in.Name
	}
	if err := s.launch(line); err != nil {
		return err
	}
	undo = nil
	return nil
}

// once turns settings into a command that runs a container and saves nothing.
func once(name, text string, c *guest.Config) (string, error) {
	if c.Run == nil || c.Own || c.Autostart || c.Restart || c.Console || c.Image != nil {
		return "", refuse(http.StatusBadRequest, "Only a container that shares the address of the machine can run without saved settings.")
	}
	flags := map[string]string{"memory": "-m", "cpus": "--cpus", "forward": "-p", "mount": "-v", "env": "-e"}
	words, args := []string{"timmy", "run", "-d", "--name", name}, []string{}
	for _, word := range strings.Fields(text) {
		key, value, _ := strings.Cut(word, "=")
		switch flag := flags[key]; {
		case key == "arg":
			args = append(args, quote(value))
		case key == "memory":
			words = append(words, flag, value+"m")
		case flag != "":
			words = append(words, flag, quote(value))
		case key != "run" && key != "guest":
			return "", refuse(http.StatusBadRequest, "%s needs saved settings.", key)
		}
	}
	// An image never starts with a dash, or it would be an option.
	return strings.Join(append(append(words, "--", quote(string(c.Run))), args...), " "), nil
}

var bare = regexp.MustCompile(`^[A-Za-z0-9_./:=@,%+-]+$`)

// quote is for the words of a timmy command, see internal/guest/timmy.go.
func quote(word string) string {
	if bare.MatchString(word) {
		return word
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(word) + `"`
}

// changeSettings replaces those of a saved workload, from the next start on.
func (s *Server) changeSettings(w http.ResponseWriter, r *http.Request, name string) error {
	var in struct{ Text string }
	if err := readJSON(w, r, 16<<10, &in); err != nil {
		return err
	}
	g, err := s.workload(name)
	if err != nil {
		return err
	}
	if g.Settings == nil {
		return refuse(http.StatusConflict, "%s has no saved settings.", name)
	}
	if _, err := parse(name, in.Text); err != nil {
		return err
	}
	defer s.changed()
	return explain(s.sys.Files.Update("/"+name+guest.Suffix, []byte(in.Text), false))
}

// forget removes the settings of a workload. Its volumes stay.
func (s *Server) forget(name string) error {
	g, err := s.workload(name)
	if err != nil {
		return err
	}
	if g.State != "off" {
		return refuse(http.StatusConflict, "Stop %s first.", name)
	}
	if g.Settings == nil {
		return refuse(http.StatusConflict, "%s has no saved settings.", name)
	}
	defer s.changed()
	_, err = s.sys.Files(disk.HostUnlink, "/"+name+guest.Suffix, 0, nil)
	return explain(err)
}

var projectFile = regexp.MustCompile(`^(/[A-Za-z0-9_.][A-Za-z0-9_.-]*){2,}$`)

const maxText = 256 << 10 // of a file in the page, and what Timmy takes

// runProject starts a Compose project, after saving its file if there is text.
func (s *Server) runProject(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Path, Text string }
	if err := readJSON(w, r, 2*maxText, &in); err != nil {
		return err
	}
	name, err := files.Path(in.Path)
	if err != nil || !projectFile.MatchString(name) {
		return refuse(http.StatusBadRequest, "The file needs a folder of its own and a path without spaces, such as /shop/compose.yaml.")
	}
	if len(in.Text) > maxText {
		return refuse(http.StatusRequestEntityTooLarge, "The file can have 256 KiB.")
	}
	if strings.TrimSpace(in.Text) != "" {
		if err := s.makeFolders(path.Dir(name)); err != nil {
			return err
		}
		if err := explain(s.sys.Files.Update(name, []byte(in.Text), false)); err != nil {
			return err
		}
	} else if _, err := s.sys.Files.Stat(name); err != nil {
		return explain(err)
	}
	defer s.changed()
	return s.launch("timmy compose -f " + name + " up -d")
}

func (s *Server) makeFolders(name string) error {
	if name == "/" {
		return nil
	}
	if e, err := s.sys.Files.Stat(name); err == nil {
		if !e.Directory {
			return refuse(http.StatusConflict, "%s is a file, not a folder.", name)
		}
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return explain(err)
	}
	if err := s.makeFolders(path.Dir(name)); err != nil {
		return err
	}
	_, err := s.sys.Files(disk.HostMkdir, name, 0, nil)
	return explain(err)
}

func (s *Server) createVolume(v newVolume) error {
	if !guest.VolumeName([]byte(v.Name)) {
		return refuse(http.StatusBadRequest, "The name of a volume has 1 to 32 letters, digits, dots, dashes or underscores.")
	}
	return s.quiet("volume create " + v.Name + " " + strconv.Itoa(v.MiB))
}
