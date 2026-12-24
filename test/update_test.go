//go:build integration

package test

import (
	"bytes"
	"crypto/tls"
	"debug/elf"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adrianliechti/capybara/internal/block"
	"github.com/adrianliechti/capybara/internal/update"
	"github.com/adrianliechti/capybara/test/firmware"
)

// updated is a machine that starts from the image that a user writes to its
// disk. A PC does all of it itself, with its real firmware and loader. QEMU has
// no firmware for a Raspberry Pi. There the model in test/firmware chooses the
// kernel, and what memory keeps over a reset goes to the next QEMU.
type updated struct {
	*machine
	t       *testing.T
	board   string // empty for a PC
	path    string // of the disk
	flags   string
	others  []string // QEMU's options for more disks
	port    int
	base    []byte // an update with the version that make has built
	version string // of that
	remote  *remote

	dir     string
	run     int
	socket  string
	tryboot bool // the kernel has asked the firmware for it
	usb     bool // the next start is over USB
}

func newUpdated(t *testing.T) *updated {
	t.Helper()
	name := os.Getenv("TEST_UPDATE") // without .img and .update
	if name == "" {
		t.Skip("run make PLATFORM=pc test-updates or make test-pi4")
	}
	t.Setenv("TEST_TIMEOUT", "30m") // each version is on trial for a minute
	u := &updated{t: t, board: os.Getenv("TEST_BOARD"), dir: t.TempDir(), port: freePort(t)}
	u.path, u.remote = filepath.Join(u.dir, "disk.img"), newRemote(t, u.port)
	var err error
	if u.base, err = os.ReadFile(name + ".update"); err != nil {
		t.Fatal(err)
	}
	var h update.Header
	if !h.Read(u.base[update.HeaderSector*block.SectorSize:][:block.SectorSize]) {
		t.Fatal("the build has no update")
	}
	u.version = string(h.Version())
	copyImage(t, name+".img", u.path)
	if err := os.Truncate(u.path, 4<<30); err != nil {
		t.Fatal(err)
	}
	u.flags = strings.Replace(os.Getenv("QEMUFLAGS"), "ipv6=off", fmt.Sprintf("ipv6=off,hostfwd=tcp:127.0.0.1:%d-:8443", u.port), 1)
	return u
}

// start switches the power on, and returns what the kernel says.
func (u *updated) start() string {
	u.t.Helper()
	u.tryboot = false
	return u.launch("")
}

func (u *updated) launch(kept string) string {
	u.t.Helper()
	u.power(kept)
	return u.banner()
}

func (u *updated) power(kept string) {
	u.t.Helper()
	u.run++
	flags, opts := u.flags, append(diskArgs(u.path), u.others...)
	if u.board != "" {
		disk, err := os.Open(u.path)
		if err != nil {
			u.t.Fatal(err)
		}
		choice, err := firmware.Choose(disk, u.board, u.tryboot)
		disk.Close()
		if err != nil {
			u.t.Fatal(err)
		}
		if choice.Config["kernel_address"] != "0x80000" || choice.Config["arm_64bit"] != "1" {
			u.t.Fatalf("config.txt says %v", choice.Config)
		}
		if u.usb {
			clear(choice.Kernel[176:184]) // where it finds its slot, see cmd/piimage
			u.usb = false
		}
		kernel := filepath.Join(u.dir, "kernel8.img")
		if err := os.WriteFile(kernel, choice.Kernel, 0o600); err != nil {
			u.t.Fatal(err)
		}
		at := strings.Index(flags, "-kernel ")
		flags = strings.TrimSpace(flags[:at]) + " -kernel " + kernel
		u.socket = controlSocket(u.t)
		opts = append(opts, "-action", "reboot=shutdown,shutdown=pause", "-qmp", "unix:"+u.socket+",server=on,wait=off", "-d", "unimp", "-D", u.log())
		if u.board == "pi5" {
			opts = append(opts, "-trace", "bcm2712_property_reboot_flags")
		}
		if kept != "" {
			opts = append(opts, "-device", "loader,file="+kept+",addr=0x0b000000,force-raw=on")
		}
	}
	u.t.Setenv("QEMUFLAGS", flags)
	u.machine = boot(u.t, opts...)
	u.crashes = true
}

func (u *updated) log() string { return filepath.Join(u.dir, fmt.Sprintf("qemu%d.log", u.run)) }

func (u *updated) banner() string {
	u.t.Helper()
	u.until("\nCapybara OS  /  ")
	return u.until("Type help for commands.\n") + u.until(prompt)
}

// next goes along with a reset of the machine.
func (u *updated) next() string {
	u.t.Helper()
	if u.board == "" {
		return u.banner()
	}
	return u.launch(u.reset())
}

// nextFlawed does so for a version that does not come as far as the shell, and
// for the one after it.
func (u *updated) nextFlawed() {
	u.t.Helper()
	kept := u.reset()
	u.power(kept)
	kept = u.reset()
	if u.tryboot {
		u.t.Fatal("the firmware would start it again")
	}
	u.launch(kept)
}

// reset waits until a board starts again, and returns what memory keeps.
func (u *updated) reset() string {
	u.t.Helper()
	go io.Copy(io.Discard, u.out)
	command := query(u.t, u.socket)
	for i := 0; ; i++ {
		if state := string(command("query-status", map[string]any{})); strings.Contains(state, `"shutdown"`) || strings.Contains(state, `"paused"`) {
			break
		}
		if i == 3600 {
			u.t.Fatal("no reset")
		}
		time.Sleep(100 * time.Millisecond)
	}
	kept := filepath.Join(u.dir, "kept")
	command("pmemsave", map[string]any{"val": 0x0b000000, "size": 64 << 10, "filename": kept})
	log, err := os.ReadFile(u.log())
	if err != nil {
		u.t.Fatal(err)
	}
	// The emulated Pi 4 does not know the message, and says so.
	u.tryboot = strings.Contains(string(log), "unhandled tag 0x00038064") || strings.Contains(string(log), "reboot flags 0x1")
	u.off()
	return kept
}

// off takes the power away.
func (u *updated) off() {
	u.cmd.Process.Kill()
	u.cmd.Wait()
}

func (u *updated) connect() {
	u.t.Helper()
	u.choose(secret)
	u.remote.login(u.print())
}

func (u *updated) client(args ...string) (string, error) {
	return u.remote.try(secret, "", args...)
}

// ready waits for the service, which starts after the shell.
func (u *updated) ready() {
	u.t.Helper()
	for range 240 {
		if _, err := u.client("update"); err == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	u.t.Fatal("no answer from the service")
}

type outcome struct {
	out string
	err error
}

// begin runs capy, which waits until the machine has decided.
func (u *updated) begin(args ...string) chan outcome {
	done := make(chan outcome, 1)
	go func() {
		out, err := u.client(args...)
		done <- outcome{out, err}
	}()
	return done
}

func (u *updated) wait(done chan outcome) outcome {
	u.t.Helper()
	for {
		select {
		case got := <-done:
			u.sync()
			return got
		case <-time.After(5 * time.Second):
			u.sync() // whoever does not read what QEMU writes makes it wait
		}
	}
}

// sync reads what the kernel has said by itself, up to a new prompt.
func (u *updated) sync() {
	u.t.Helper()
	u.send("cat its.end")
	u.until("cat its.end\nerror: file not found\n" + prompt)
}

// release is an update with another version, and maybe with other instructions
// at the start of functions.
func (u *updated) release(version string, flaws map[string][]byte) string {
	u.t.Helper()
	data := bytes.Clone(u.base)
	version = (version + strings.Repeat("-", len(u.version)))[:len(u.version)]
	if bytes.Count(data[update.HeadSectors*block.SectorSize:], []byte(u.version)) == 0 {
		u.t.Fatal("the kernel does not have its version")
	}
	data = bytes.ReplaceAll(data, []byte(u.version), []byte(version))
	kernel, err := elf.Open(os.Getenv("TEST_KERNEL"))
	if err != nil {
		u.t.Fatal(err)
	}
	defer kernel.Close()
	symbols, err := kernel.Symbols()
	if err != nil {
		u.t.Fatal(err)
	}
	for name, code := range flaws {
		found := false
		for _, s := range symbols {
			if s.Name != name {
				continue
			}
			text := kernel.Sections[s.Section]
			old := make([]byte, 64)
			if _, err := text.ReadAt(old, int64(s.Value-text.Addr)); err != nil {
				u.t.Fatal(err)
			}
			if bytes.Count(data, old) != 1 {
				u.t.Fatalf("%s is in the update %d times", name, bytes.Count(data, old))
			}
			copy(data[bytes.Index(data, old):], code)
			found = true
		}
		if !found {
			u.t.Fatalf("the kernel has no %s", name)
		}
	}
	return u.seal(data, u.machineKind(), version)
}

func (u *updated) machineKind() string {
	if u.board != "" {
		return "pi"
	}
	return "pc"
}

func (u *updated) seal(data []byte, kind, version string) string {
	u.t.Helper()
	var h update.Header
	h.Read(u.base[update.HeaderSector*block.SectorSize:][:block.SectorSize])
	if !update.Seal(data, kind, version, h.Stamp, update.A) {
		u.t.Fatal("no header")
	}
	return u.save(kind+"-"+version, data)
}

func (u *updated) save(name string, data []byte) string {
	u.t.Helper()
	path := filepath.Join(u.dir, name+".update")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		u.t.Fatal(err)
	}
	return path
}

// status checks what the shell says about the versions.
func (u *updated) status(want ...string) string {
	u.t.Helper()
	u.send("update")
	got := u.until(prompt)
	for _, text := range want {
		if !strings.Contains(got, text) {
			u.t.Fatalf("no %q in %q", text, got)
		}
	}
	return got
}

// intact checks the files and volumes, which no update may touch.
func (u *updated) intact() {
	u.t.Helper()
	u.expect("cat note", "kept\n")
	u.send("volume")
	if got := u.until(prompt); !strings.Contains(got, "disk   data") {
		u.t.Fatal(got)
	}
}

// pad is how release makes a version out of a short name.
func (u *updated) pad(version string) string {
	return (version + strings.Repeat("-", len(u.version)))[:len(u.version)]
}

// good sends a version that works, or goes to the other one, and returns after
// it stays.
func (u *updated) good(file, version, slot string) {
	u.t.Helper()
	done := u.begin("update", file)
	if got := u.next(); strings.Contains(got, "crash") || strings.Contains(got, "stopped") {
		u.t.Fatal(got)
	}
	got := u.wait(done)
	if got.err != nil || !strings.Contains(got.out, "Version "+version+" works and stays.\n") {
		u.t.Fatalf("%v: %s", got.err, got.out)
	}
	u.status("version  " + version + ", in slot " + slot + "\n")
	u.intact()
	u.decided(slot)
}

// bad sends a version that does not work, and returns when the old one is back.
// The new one can have come as far as the shell.
func (u *updated) bad(file, version, old, slot, reason string) {
	u.t.Helper()
	done := u.begin("update", file)
	if u.board == "" {
		u.until("Version " + version + " was taken back: ")
	} else {
		u.nextFlawed()
	}
	got := u.wait(done)
	if got.err == nil || !strings.Contains(got.out, "version "+version+" was taken back: "+reason) || !strings.Contains(got.out, "Version "+old+" runs again") {
		u.t.Fatalf("%v: %s", got.err, got.out)
	}
	u.status("version  "+old+", in slot "+slot+"\n", "Version "+version+" was taken back: "+reason)
	u.intact()
	u.decided(slot)
}

// decided has the firmware's model look at the disk of a board. This slot
// starts, also if the firmware still had the flag for a trial.
func (u *updated) decided(slot string) {
	u.t.Helper()
	if u.board == "" {
		return
	}
	disk, err := os.Open(u.path)
	if err != nil {
		u.t.Fatal(err)
	}
	defer disk.Close()
	for _, tryboot := range []bool{false, true} {
		choice, err := firmware.Choose(disk, u.board, tryboot)
		if err != nil {
			u.t.Fatal(err)
		}
		if choice.Partition != int(slot[0]-'A')+2 {
			u.t.Fatalf("partition %d starts, not slot %s", choice.Partition, slot)
		}
	}
}

// put sends a part of an update without capy, and returns the answer.
func (u *updated) put(data io.Reader, size int64) (int, string, error) {
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
	url := "https://" + u.remote.address
	session, err := logIn(c, url, secret, true)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequest("PUT", url+"/v1/update", data)
	if err != nil {
		return 0, "", err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", session)
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text), err
}

// begun returns a machine with some files and volumes and the service.
func begun(t *testing.T) *updated {
	u := newUpdated(t)
	if got := u.start(); !strings.Contains(got, "WFS2 mounted, first start, volumes 3830 MiB") {
		t.Fatal(got)
	}
	u.status("version  "+u.version+", in slot A\n", "other    none\n")
	u.expect("update switch", "error: there is no other version\n")
	u.fill()
	return u
}

func (u *updated) fill() {
	u.t.Helper()
	u.expect("write note kept", "")
	u.expect("volume create data 100", "")
	u.connect()
}

// Two updates in a row, then back by hand.
func TestUpdate(t *testing.T) {
	u := begun(t)
	two, three := u.pad("two"), u.pad("three")
	u.good(u.release("two", nil), two, "B")
	u.status("other    " + u.version + ", update switch goes there\n")
	u.good(u.release("three", nil), three, "A")
	u.good("switch", two, "B")
	// A restart changes nothing.
	u.send("reboot")
	u.next()
	u.status("version  "+two+", in slot B\n", "other    "+three)
	u.intact()
}

// The files and volumes are on a drive, and the boot files on the card.
func TestUpdateFromCard(t *testing.T) {
	onPi5(t)
	if onNVMe() {
		t.Skip("the drive has the boot files")
	}
	u := newUpdated(t)
	data := filepath.Join(u.dir, "drive.img")
	usbImage(t, data, "1024")
	u.others = slotDrive(data, "")
	if got := u.start(); !strings.Contains(got, "NVMe  /  WFS2 mounted") {
		t.Fatal(got)
	}
	u.fill()
	two := u.pad("two")
	u.good(u.release("two", nil), two, "B")
	u.bad(u.release("crash", map[string][]byte{"main.superviseUpdate": {0, 0, 0, 0}}), u.pad("crash"), two, "B", "it crashed. Kernel exception ")
	u.drives("card    3839 MiB, not in use")
}

// A board that got its version over USB installs another one on its card, next
// to the one that is there.
func TestUpdateOverUSB(t *testing.T) {
	u := newUpdated(t)
	if u.board == "" {
		t.Skip("only for a Raspberry Pi")
	}
	u.usb = true
	u.start()
	u.status("version  "+u.version+", not from the disk, which starts "+u.version+", in slot A\n", "other    none\n")
	u.fill()
	two := u.pad("two")
	u.good(u.release("two", nil), two, "B")
	u.status("other    " + u.version + ", update switch goes there\n")
}

// What does not work gives way to the version before, which says why.
func TestUpdateTakenBack(t *testing.T) {
	u := begun(t)
	crash, hang := []byte{0x0f, 0x0b}, []byte{0xeb, 0xfe} // UD2, JMP to itself
	if u.board != "" {
		crash, hang = []byte{0, 0, 0, 0}, []byte{0, 0, 0, 0x14}
	}
	hung := "it hung, and the watchdog reset the machine"
	if u.board != "" {
		// Each start is another QEMU, which does not know why the last one ended.
		hung = "it hung, or somebody reset the machine"
	}
	for _, flaw := range []struct {
		version, function string
		code              []byte
		reason            string
	}{
		{"crash", "main.superviseUpdate", crash, "it crashed. Kernel exception "},
		{"hang", "main.superviseUpdate", hang, hung},
		{"no-kernel", "main.initRecovery", hang, "it did not get as far as its kernel"},
	} {
		u.bad(u.release(flaw.version, map[string][]byte{flaw.function: flaw.code}), u.pad(flaw.version), u.version, "A", flaw.reason)
	}
	// The next one works, and nobody remembers the others.
	two := u.pad("two")
	u.good(u.release("two", nil), two, "B")
	if got := u.status(); strings.Contains(got, "taken back") {
		t.Fatal(got)
	}
}

// Nothing starts from an update that is damaged, incomplete or for another
// machine, and it is not even tried.
func TestUpdateRefused(t *testing.T) {
	u := begun(t)
	good, err := os.ReadFile(u.release("two", nil))
	if err != nil {
		t.Fatal(err)
	}
	damaged := bytes.Clone(good)
	damaged[len(damaged)/2] ^= 1
	other := map[string]string{"pc": "pi", "pi": "pc"}[u.machineKind()]
	for _, c := range []struct{ file, want string }{
		{u.save("damaged", damaged), "the checksum is wrong, the version is damaged"},
		{u.save("short", good[:len(good)/2]), "is no update, or it is damaged"},
		{u.save("text", bytes.Repeat([]byte("text"), 1<<18)), "is no update, or it is damaged"},
		{u.seal(bytes.Clone(good), other, "other"), "this update is for another kind of machine"},
	} {
		if out, err := u.client("update", c.file); err == nil || !strings.Contains(out, c.want) {
			t.Fatalf("%s: %v, %q", c.file, err, out)
		}
	}
	// The same without the checks of capy.
	for _, c := range []struct {
		data []byte
		want string
	}{
		{good[:len(good)/2&^511], "409 the update is incomplete"},
		{append(bytes.Clone(good), make([]byte, 512)...), "409 this part of an update does not belong here"},
		{make([]byte, 1<<20), "409 this is no update, or it is damaged"},
		{good[:512], "409 this is no update, it is too short"},
		{good[:1000], "400 this is no update, or it is incomplete"},
	} {
		code, text, err := u.put(bytes.NewReader(c.data), int64(len(c.data)))
		if got := fmt.Sprintf("%d %s", code, text); err != nil || !strings.HasPrefix(got, c.want) {
			t.Fatalf("%v, %q instead of %q", err, got, c.want)
		}
	}
	u.sync()
	u.status("version  "+u.version+", in slot A\n", "other    none\n")
	u.send("reboot")
	u.next()
	u.status("version  "+u.version+", in slot A\n", "other    none\n")
	u.intact()
	u.ready()
	u.good(u.release("two", nil), u.pad("two"), "B")
}

// slowly gives half of the data and then waits.
type slowly struct {
	io.Reader
	half chan bool
}

func (s *slowly) Read(b []byte) (int, error) {
	n, err := s.Reader.Read(b)
	if err == io.EOF {
		close(s.half)
		select {} // until the machine has no power
	}
	return n, err
}

// The power goes in the middle of an upload, right after the switch, and
// while the new version is on trial.
func TestUpdatePowerLoss(t *testing.T) {
	u := begun(t)
	two := u.pad("two")
	file := u.release("two", nil)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	u.good(file, two, "B")
	three, err := os.ReadFile(u.release("three", nil))
	if err != nil {
		t.Fatal(err)
	}

	half := &slowly{bytes.NewReader(three[:len(three)/2]), make(chan bool)}
	go u.put(half, int64(len(three)))
	<-half.half
	time.Sleep(2 * time.Second) // for what is under way
	u.off()
	u.start()
	u.status("version  "+two+", in slot B\n", "other    none\n")
	u.intact()
	u.decided("B")
	u.ready()

	// The machine has answered, and restarts half a second later.
	if code, text, err := u.put(bytes.NewReader(data), int64(len(data))); err != nil || code != http.StatusAccepted {
		t.Fatal(code, text, err)
	}
	u.off()
	got := u.start()
	if u.board == "" {
		// The sector says to try it, so the loader does. Then the power goes
		// again, before the version has worked for a minute.
		u.status("in slot A, on trial", "which comes back unless this one works")
		u.expect("update switch", "error: the version that runs is still on trial. It gives way with the next reboot\n")
		u.off()
		got = u.start()
	}
	if !strings.Contains(got, "taken back") {
		got += u.until(" was taken back: ")
	}
	u.sync()
	u.status("version  "+two+", in slot B\n", "was taken back: the power was lost")
	u.intact()
	u.decided("B")
	u.ready()

	// Somebody restarts the machine too early.
	done := u.begin("update", u.release("three", nil))
	u.next()
	u.status("version  " + u.pad("three") + ", in slot A, on trial")
	u.send("reboot")
	u.next()
	if got := u.wait(done); got.err == nil || !strings.Contains(got.out, "the machine was restarted or switched off during the trial") {
		t.Fatalf("%v: %s", got.err, got.out)
	}
	u.status("version  " + two + ", in slot B\n")
}

// The network does not work any more, so the version that nobody can reach
// gives up after five minutes.
func TestUpdateUnreachable(t *testing.T) {
	if os.Getenv("TEST_LONG") == "" {
		t.Skip("takes six minutes, set TEST_LONG")
	}
	u := begun(t)
	mute := []byte{0xc3} // RET
	if u.board != "" {
		mute = []byte{0xc0, 0x03, 0x5f, 0xd6}
	}
	name := "github.com/adrianliechti/capybara/internal/netstack.(*Stack).inputDHCP"
	u.bad(u.release("mute", map[string][]byte{name: mute}), u.pad("mute"), u.version, "A",
		"it did not work within five minutes: no network address")
}
