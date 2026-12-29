//go:build baremetal

package main

import (
	"unsafe"

	"github.com/adrianliechti/capybara/internal/fs"
	"github.com/adrianliechti/capybara/internal/guest"
	"github.com/adrianliechti/capybara/internal/vm"
)

const (
	stackTop            = vm.Limit - vm.Page
	stackBase           = stackTop - 8*vm.Page
	maxStrings          = 7 * vm.Page
	argumentListTooLong = ^uint64(6) // E2BIG
	badExecutable       = ^uint64(7) // ENOEXEC
)

// One page holds argc, argv, envp and auxv. The strings start on the
// following page, behind 16 random bytes. Build this in kernel memory
// before swapping address spaces, including for exec of the same image.
type arguments struct {
	words      [vm.Page / 8]uint64
	data       [maxStrings]byte
	next, used int
}

type auxiliaryVector [36]uint64

func (a *arguments) add(s string) {
	a.addBytes(unsafe.Slice(unsafe.StringData(s), len(s)))
}

func (a *arguments) addBytes(s []byte) {
	a.words[a.next] = stackBase + vm.Page + uint64(a.used)
	a.next++
	a.used += copy(a.data[a.used:], s) + 1
}

func (a *arguments) environment() {
	a.words[0] = uint64(a.next - 1)
	a.next++ // terminating nil of argv
}

func (p *process) initialStack(cmd, arg, config []byte) bool {
	a := arguments{next: 1, used: 16}
	switch {
	case p.hostShell():
		a.add("/bin/zsh")
		a.add("-f")
		if arg != nil {
			a.add("-c")
			a.addBytes(arg)
		} else if p.host.tty {
			a.add("-i")
		} else {
			a.add("-s")
		}
	case p.tool || p.admin:
		a.add("nettool")
		a.addBytes(cmd)
		a.addBytes(arg)
	case p.native() || p.config.Image != nil:
		a.addBytes(p.programPath[:p.programLen])
		for _, arg := range p.config.Args[:p.config.ArgCount] {
			a.addBytes(arg)
		}
	default:
		a.addBytes(p.programPath[:p.programLen])
		a.add("-memory")
		a.add("128")
	}
	a.environment()
	if p.hostShell() {
		a.add("PWD=/")
		a.add("LC_ALL=C")
		a.add("TZ=UTC")
		a.add("USER=root")
		a.add("LOGNAME=root")
		a.add("SHELL=/bin/zsh")
		a.add("TERM=capybara")
		if p.host.tty && p.host.owner == 0 && pixels.base != 0 {
			a.add("PS1=%F{yellow}root@capybara:%~# %f")
		} else {
			a.add("PS1=root@capybara:%~# ")
		}
	}
	a.add(guest.ConfigVariable + "=")
	a.used--
	a.used += copy(a.data[a.used:], config) + 1
	if p.temporary {
		a.add("CAPYBARA_CWD=")
		a.used--
		a.used += copy(a.data[a.used:], commandShell().Directory()) + 1
	}
	if link != nil {
		a.add("CAPYBARA_NETWORK=on")
	} else {
		a.add("CAPYBARA_NETWORK=off")
	}
	for _, env := range p.config.Env[:p.config.EnvCount] {
		a.addBytes(env)
	}
	if !p.config.HasEnv([]byte("GOMAXPROCS")) {
		a.add(goProcs[min(p.cpuTotal(), maxCPUs)])
	}
	if !p.config.HasEnv([]byte("PATH")) {
		a.add("PATH=/bin")
	}
	if !p.config.HasEnv([]byte("HOME")) {
		a.add("HOME=/")
	}
	if p.native() && p.config.Console && !p.config.HasEnv([]byte("TERM")) {
		a.add("TERM=capybara")
		if !p.config.HasEnv([]byte("TERMINFO")) {
			a.add("TERMINFO=/etc/terminfo")
		}
	}
	if !p.config.HasEnv([]byte("GODEBUG")) {
		if p.native() {
			a.add("GODEBUG=containermaxprocs=0,updatemaxprocs=0")
		} else {
			a.add("GODEBUG=asyncpreemptoff=1,containermaxprocs=0,updatemaxprocs=0")
		}
	}
	if !p.makeStack(&a, &p.auxv, p.programPath[:p.programLen]) {
		return false
	}
	p.threadEnd = 1
	p.startThread(&p.threads[0])
	return true
}

func (p *process) startThread(t *thread) {
	t.status, t.tid = runnable, p.pid
	t.sp, t.pc, t.pstate = stackBase, p.exe.Start, initialFlags
	t.initFP()
}

func (p *process) readVector(a *arguments, addr uint64) uint64 {
	if addr == 0 {
		return 0
	}
	for {
		word := p.words(addr, 1, vm.Read)
		if word == nil {
			return badAddress
		}
		ptr := word[0]
		if ptr == 0 {
			return 0
		}
		if a.next >= len(a.words)-len(auxiliaryVector{})-3 || a.used >= len(a.data) {
			return argumentListTooLong
		}
		n, err := p.userString(ptr, a.data[a.used:])
		if err == longName {
			return argumentListTooLong
		}
		if err != 0 {
			return err
		}
		a.words[a.next] = stackBase + vm.Page + uint64(a.used)
		a.next++
		a.used += n + 1
		addr += 8
	}
}

// Populate through the direct map. A failed exec must leave the caller's
// old code, stack, descriptors and signal state intact.
func (m *memory) makeStack(a *arguments, aux *auxiliaryVector, path []byte) bool {
	if a.used+len(path) >= len(a.data) || !m.space.Set(stackTop-8<<20, 8<<20, vm.Read|vm.Write, false) || !randomBytes(a.data[:16]) {
		return false
	}
	execName := stackBase + vm.Page + uint64(a.used)
	a.used += copy(a.data[a.used:], path) + 1
	caps, caps2 := hwcap()
	*aux = auxiliaryVector{
		3, m.exe.PHDR, 4, 56, 5, m.exe.PHNum, // AT_PHDR, AT_PHENT, AT_PHNUM
		6, vm.Page, // AT_PAGESZ
		7, m.exe.Base, // AT_BASE, zero on a static launch
		11, 0, 12, 0, 13, 0, 14, 0, // uid, euid, gid, egid
		17, 100, 23, 0, // AT_CLKTCK, AT_SECURE
		31, execName, // AT_EXECFN
		16, caps, 26, caps2, // AT_HWCAP and AT_HWCAP2
		25, stackBase + vm.Page, // AT_RANDOM
		9, m.exe.Entry, // AT_ENTRY
		33, vdso, // AT_SYSINFO_EHDR
		0, 0,
	}
	copy(a.words[a.next+1:], aux[:])
	page := m.physical(stackBase, vm.Write)
	if page == 0 {
		return false
	}
	*(*[vm.Page / 8]uint64)(unsafe.Pointer(page)) = a.words
	for at := 0; at < a.used; at += vm.Page {
		dst := m.physical(stackBase+vm.Page+uint64(at), vm.Write)
		if dst == 0 {
			return false
		}
		copy(raw(uint64(dst), vm.Page), a.data[at:min(at+vm.Page, a.used)])
	}
	return true
}

// executable opens a snapshot of an executable on this application's
// private mount. Never look up an arbitrary volume or a shell path here.
func (p *process) executable(path []byte) (*guestImage, []byte, uint64) {
	var f description
	if err := p.fileAtPath(path, &f); err != 0 {
		return nil, nil, err
	}
	if f.kind == executableFile {
		if f.image != nil {
			f.image.users++
		}
		return f.image, f.program, 0
	}
	if f.kind != regularFile {
		return nil, nil, accessDenied
	}
	st := p.statData(&f)
	if st.mode&0111 == 0 {
		return nil, nil, accessDenied
	}
	if st.size < 64 || st.size > vm.MaxExecSize {
		return nil, nil, badExecutable
	}
	return p.snapshot(f.id, 0, st.size)
}

// A PT_INTERP path uses the same root, symlink rules and executable checks
// as execve. The kernel reads both objects before replacing the old address
// space. Shared libraries are opened later by the interpreter in user mode.
func (p *process) loadInterpreter(m *memory) uint64 {
	name := m.exe.Interpreter
	if len(name) == 0 {
		return 0
	}
	d := p.app.disk
	if !p.native() || d == nil {
		return noEntry
	}
	var raw, out [fs.MaxPath]byte
	if len(name) > len(raw) {
		return longName
	}
	d.lock()
	path, err := p.walkPath(atCWD, raw[:], copy(raw[:], name), out[:], true, false)
	var data []byte
	if err == 0 {
		m.interp, data, err = p.executable(path)
	}
	d.unlock()
	if err != 0 {
		return err
	}
	if m.exe.AddInterpreter(data) != vm.ImageOK {
		return badExecutable
	}
	return 0
}

func (p *process) execve(t *thread, filename, argv, envp uint64) uint64 {
	if !p.canFork() || p.execing {
		return notPermitted
	}
	a := arguments{next: 1, used: 16}
	if err := p.readVector(&a, argv); err != 0 {
		return err
	}
	if a.next == 1 {
		a.add("")
	}
	a.environment()
	if err := p.readVector(&a, envp); err != 0 {
		return err
	}
	if p.hostShell() {
		var buf [fs.HostPath]byte
		path, e := p.hostResolve(atCWD, filename, buf[:], false)
		if e != 0 {
			return e
		}
		if string(path) == "/proc/self/exe" {
			path = p.programPath[:p.programLen]
		}
		program := hostBinary(path)
		if program == nil {
			return noEntry
		}
		return p.replace(t, nil, program, path, &a)
	}
	var buf [fs.MaxPath]byte
	d := p.app.disk
	if d != nil {
		d.lock()
	}
	path, err := p.pathAt(atCWD, filename, buf[:], true, false)
	if err != 0 {
		if d != nil {
			d.unlock()
		}
		return err
	}
	img, program, err := p.executable(path)
	if d != nil {
		d.unlock()
	}
	if err != 0 {
		return err
	}
	if string(path) == "/proc/self/exe" {
		path = p.programPath[:p.programLen]
	}
	return p.replace(t, img, program, path, &a)
}

// The new address space owns the executable and its interpreter, including
// on failure while the caller's original address space is still active.
func (p *process) replace(t *thread, img *guestImage, data, path []byte, a *arguments) uint64 {
	fresh := memory{account: p.app, image: img}
	if a.used+len(path) >= len(a.data) {
		fresh.release()
		return argumentListTooLong
	}
	var aux auxiliaryVector
	if err := fresh.load(data, p.slot, p.limit); err != 0 {
		fresh.release()
		return err
	}
	if err := p.loadInterpreter(&fresh); err != 0 {
		fresh.release()
		return err
	}
	if !fresh.mapVDSO() || !fresh.makeStack(a, &aux, path) {
		fresh.release()
		return noMemory
	}
	if p.execing || p.exited {
		fresh.release()
		return again
	}
	p.execing = true
	p.deactivate()
	p.evacuate()
	p.closeFiles(true)
	p.memory.release()
	p.memory, p.program, p.auxv = fresh, data, aux
	p.programLen = copy(p.programPath[:], path)
	mask, pending := t.mask, t.pending
	for sig, a := range p.actions {
		if a.handler > 1 {
			p.actions[sig] = action{}
		}
	}
	p.threads = [len(p.threads)]thread{}
	t.running, t.mask, t.pending = true, mask, pending
	p.startThread(t)
	p.execing, p.execed = false, true
	p.activate()
	p.releaseParent()
	return 0
}
