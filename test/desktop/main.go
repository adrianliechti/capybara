// Command desktop checks what a desktop needs from a kernel: memory that
// processes pass each other as files, and pseudo-terminals. It runs on
// Linux and as a native guest. With display it checks the screen and the
// input devices, which only the test in QEMU can use.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	addSeals, getSeals = 1033, 1034
	sealShrink         = 2
	sealGrow           = 4
	sealWrite          = 8
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func require(ok bool, what ...any) {
	if !ok {
		panic(fmt.Sprintln(what...))
	}
}

func ioctl(f *os.File, request, arg uintptr) syscall.Errno {
	c, err := f.SyscallConn()
	check(err)
	var errno syscall.Errno
	check(c.Control(func(fd uintptr) { _, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, request, arg) }))
	return errno
}

func memfd(name string) *os.File {
	b := append([]byte(name), 0)
	fd, _, errno := syscall.Syscall(memfdCreate, uintptr(unsafe.Pointer(&b[0])), 3, 0)
	require(errno == 0, "memfd_create:", errno)
	return os.NewFile(fd, name)
}

func fcntl(f *os.File, cmd, arg uintptr) (uintptr, syscall.Errno) {
	n, _, errno := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), cmd, arg)
	return n, errno
}

// The child fills a file that it gets as descriptor 3 and leaves the
// result as a mapping, so nothing but shared memory carries it.
func painter() {
	f := os.NewFile(3, "pixels")
	st, err := f.Stat()
	check(err)
	b, err := syscall.Mmap(3, 0, int(st.Size()), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	for i := range b {
		b[i] = byte(i >> 8)
	}
}

func memory() {
	const size = 1 << 20
	f := memfd("pixels")
	check(f.Truncate(size))
	b, err := syscall.Mmap(int(f.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "DESKTOP_CHILD=painter")
	cmd.ExtraFiles = []*os.File{f}
	out, err := cmd.CombinedOutput()
	require(err == nil, "painter:", err, string(out))
	for i, ch := range b {
		if ch != byte(i>>8) {
			panic(fmt.Sprint("shared byte ", i, " is ", ch))
		}
	}
	// A second mapping at an offset, and the ordinary file calls.
	tail, err := syscall.Mmap(int(f.Fd()), 8192, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
	check(err)
	require(tail[0] == 32 && tail[4095] == 47, "mapping at an offset")
	b[8192] = 99
	require(tail[0] == 99, "two mappings of one page")
	small := make([]byte, 300)
	n, err := f.ReadAt(small, 8100)
	require(n == 300 && err == nil && small[92] == 99 && small[0] == 31, "pread")
	_, err = f.WriteAt([]byte("hello"), 12287-2)
	check(err)
	require(string(b[12285:12290]) == "hello", "pwrite across pages")
	end, err := f.Seek(0, io.SeekEnd)
	require(end == size && err == nil, "size", end)

	// The keymap of a compositor is mapped privately.
	private, err := syscall.Mmap(int(f.Fd()), 0, 16384, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE)
	check(err)
	require(string(private[12285:12290]) == "hello", "private mapping")
	private[0] = 77
	require(b[0] == 0, "private write leaked")

	// Growth keeps the contents. Shrinking loses the rest for good.
	check(f.Truncate(2 * size))
	big, err := syscall.Mmap(int(f.Fd()), 0, 2*size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	require(big[8192] == 99 && big[size+5] == 0, "after growing")
	big[size+5] = 1
	check(syscall.Munmap(big))
	check(f.Truncate(size))
	check(f.Truncate(2 * size))
	_, err = f.ReadAt(small[:1], size+5)
	require(err == nil && small[0] == 0, "old data after growing again")
	check(f.Truncate(size))

	_, errno := fcntl(f, addSeals, sealWrite)
	require(errno == syscall.EBUSY, "write seal with a writable mapping:", errno)
	_, errno = fcntl(f, addSeals, sealShrink|sealGrow)
	require(errno == 0, "seals:", errno)
	require(f.Truncate(4096) != nil && f.Truncate(2*size) != nil, "sealed size")
	seals, _ := fcntl(f, getSeals, 0)
	require(seals == sealShrink|sealGrow, "seals are", seals)
	check(syscall.Munmap(b))
	check(syscall.Munmap(tail)) // read-only, but mprotect could change that
	_, errno = fcntl(f, addSeals, sealWrite)
	require(errno == 0, "write seal:", errno)
	sealed, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
	check(err)
	err = syscall.Mprotect(sealed, syscall.PROT_READ|syscall.PROT_WRITE)
	require(err == syscall.EACCES, "make a sealed mapping writable:", err)
	check(syscall.Munmap(sealed))
	_, err = f.WriteAt([]byte("x"), 0)
	require(errors.Is(err, syscall.EPERM), "write to a sealed file:", err)
	_, err = syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	require(err == syscall.EPERM, "map a sealed file:", err)
	name, err := os.Readlink(fmt.Sprint("/proc/self/fd/", f.Fd()))
	require(err == nil && name == "/memfd:pixels (deleted)", "name", name, err)
	check(syscall.Munmap(private))
	check(f.Close())

	// Every window resize makes a new one. None may stay behind.
	for i := range 600 {
		f := memfd("round")
		check(f.Truncate(1 << 20))
		b, err := syscall.Mmap(int(f.Fd()), 0, 1<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		check(err)
		check(f.Close())
		b[i] = 1
		b[1<<20-1] = 1
		check(syscall.Munmap(b))
	}
	fmt.Println("memory OK")
}

// A client hands its pixels to the compositor over a socket.
func passing() {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	check(err)
	f := memfd("passed")
	check(f.Truncate(4096))
	check(syscall.Sendmsg(pair[0], []byte("x"), syscall.UnixRights(int(f.Fd())), nil, 0))
	check(f.Close())
	oob := make([]byte, 64)
	_, n, _, _, err := syscall.Recvmsg(pair[1], make([]byte, 1), oob, 0)
	check(err)
	msgs, err := syscall.ParseSocketControlMessage(oob[:n])
	check(err)
	fds, err := syscall.ParseUnixRights(&msgs[0])
	check(err)
	b, err := syscall.Mmap(fds[0], 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	b[100] = 5
	check(syscall.Close(fds[0]))
	require(b[100] == 5, "mapping after close")
	check(syscall.Munmap(b))
	check(syscall.Close(pair[0]))
	check(syscall.Close(pair[1]))
	fmt.Println("passing OK")
}

type size struct{ rows, columns, x, y uint16 }

func window(f *os.File) size {
	var s size
	errno := ioctl(f, 0x5413, uintptr(unsafe.Pointer(&s)))
	require(errno == 0, "TIOCGWINSZ:", errno)
	return s
}

// shell plays the program in a terminal window.
func shell() {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	check(err)
	var group int32
	errno := ioctl(tty, 0x540f, uintptr(unsafe.Pointer(&group)))
	require(errno == 0 && int(group) == syscall.Getpgrp(), "foreground group", group, errno)
	check(tty.Close())
	link, err := os.Readlink("/proc/self/fd/0")
	require(err == nil && strings.HasPrefix(link, "/dev/pts/"), "ttyname", link, err)
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH, syscall.SIGINT)
	s := window(os.Stdin)
	fmt.Printf("ready %d %d\n", s.rows, s.columns)
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadString('\n')
	check(err)
	fmt.Printf("line %q\n", line)
	fmt.Println(<-resized)
	s = window(os.Stdin)
	fmt.Printf("size %d %d\n", s.rows, s.columns)
	fmt.Println(<-resized)
	// Raw mode, as in an editor.
	var mode [60]byte
	require(ioctl(os.Stdin, 0x5401, uintptr(unsafe.Pointer(&mode))) == 0, "TCGETS")
	raw := mode
	local := (*uint32)(unsafe.Pointer(&raw[12]))
	*local &^= 1 | 2 | 8
	require(ioctl(os.Stdin, 0x5402, uintptr(unsafe.Pointer(&raw))) == 0, "TCSETS")
	fmt.Println("raw")
	key := make([]byte, 3)
	_, err = io.ReadFull(in, key)
	check(err)
	fmt.Printf("keys %q\n", key)
	// More than the ring holds, so the writer has to wait.
	os.Stdout.Write(bytes.Repeat([]byte("0123456789abcde\n"), 4096))
	fmt.Println("done")
	signal.Reset()
	if len(os.Getenv("DESKTOP_STAY")) != 0 {
		time.Sleep(time.Minute)
	}
}

type terminal struct {
	*os.File
	text []byte
}

func (t *terminal) until(want string) {
	check(t.SetReadDeadline(time.Now().Add(20 * time.Second)))
	b := make([]byte, 4096)
	for !bytes.Contains(t.text, []byte(want)) {
		n, err := t.Read(b)
		t.text = append(t.text, b[:n]...)
		if err != nil {
			panic(fmt.Sprintf("%v before %q in %q", err, want, t.text))
		}
	}
	t.text = t.text[bytes.Index(t.text, []byte(want))+len(want):]
}

func startShell(stay bool) (*terminal, *exec.Cmd) {
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	check(err)
	t := &terminal{File: os.NewFile(uintptr(fd), "/dev/ptmx")}
	var number, unlock int32
	require(ioctl(t.File, 0x80045430, uintptr(unsafe.Pointer(&number))) == 0, "TIOCGPTN")
	path := fmt.Sprint("/dev/pts/", number)
	_, err = os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	require(errors.Is(err, syscall.EIO), "locked slave:", err)
	require(ioctl(t.File, 0x40045431, uintptr(unsafe.Pointer(&unlock))) == 0, "TIOCSPTLCK")
	require(ioctl(t.File, 0x5414, uintptr(unsafe.Pointer(&size{rows: 30, columns: 100}))) == 0, "TIOCSWINSZ")
	slave, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOCTTY, 0)
	check(err)
	st, err := slave.Stat()
	require(err == nil && st.Mode()&os.ModeCharDevice != 0, "slave mode", st, err)
	require(st.Sys().(*syscall.Stat_t).Rdev>>8 == 136, "slave device")
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "DESKTOP_CHILD=shell")
	if stay {
		cmd.Env = append(cmd.Env, "DESKTOP_STAY=1")
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	check(cmd.Start())
	check(slave.Close())
	return t, cmd
}

func terminals() {
	for i := range 3 {
		t, cmd := startShell(i == 1)
		t.until("ready 30 100\r\n")
		_, err := t.WriteString("abx\x7fc\r")
		check(err)
		t.until("abx\b \bc\r\n") // echo with an erased letter
		t.until(`line "abc\n"` + "\r\n")
		require(ioctl(t.File, 0x5414, uintptr(unsafe.Pointer(&size{rows: 40, columns: 120}))) == 0, "TIOCSWINSZ")
		t.until("window changed\r\n")
		t.until("size 40 120\r\n")
		_, err = t.Write([]byte{3})
		check(err)
		t.until("interrupt\r\n")
		t.until("raw\r\n")
		_, err = t.WriteString("q\x03\r")
		check(err)
		t.until(`keys "q\x03\n"` + "\r\n")
		if i == 2 {
			time.Sleep(100 * time.Millisecond) // the ring is full by now
		}
		t.until(strings.Repeat("0123456789abcde\r\n", 4096))
		t.until("done\r\n")
		if i == 1 {
			// Closing the window ends the program in it.
			check(t.Close())
			err := cmd.Wait()
			var exit *exec.ExitError
			require(errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signal() == syscall.SIGHUP, "hangup:", err)
			continue
		}
		check(cmd.Wait())
		_, err = t.Read(make([]byte, 1))
		require(errors.Is(err, syscall.EIO), "master after the shell:", err)
		check(t.Close())
	}
	fmt.Println("terminals OK")
}

// unopened has names of devices as descriptors, which nobody may use as such.
func unopened() {
	const path = 0x200000 // O_PATH
	for _, name := range []string{"/dev/ptmx", "/dev/dri/card0", "/dev/input/event0"} {
		fd, err := syscall.Open(name, path|syscall.O_CLOEXEC, 0)
		if errors.Is(err, os.ErrNotExist) && name != "/dev/ptmx" {
			continue
		}
		check(err)
		f := os.NewFile(uintptr(fd), name)
		var word [32]uint32
		require(ioctl(f, 0x80045430, pointer(&word)) == syscall.EBADF, "ioctl of a name")
		_, err = syscall.Read(fd, make([]byte, 32))
		require(err == syscall.EBADF, "read of a name:", err)
		check(f.Close())
	}
}

// stay waits with a window open, to be killed.
func stay() {
	t, _ := startShell(true)
	t.until("ready 30 100\r\n")
	go func() {
		t.SetReadDeadline(time.Time{})
		t.Read(make([]byte, 1)) // waits in epoll
	}()
	f := memfd("window")
	check(f.Truncate(1 << 20))
	b, err := syscall.Mmap(int(f.Fd()), 0, 1<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	check(err)
	b[5000] = 1
	fmt.Println("window open")
	time.Sleep(time.Hour)
}

func main() {
	switch os.Getenv("DESKTOP_CHILD") {
	case "painter":
		painter()
		return
	case "shell":
		shell()
		return
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "display":
			display()
		case "stay":
			stay()
		}
		return
	}
	unopened()
	memory()
	passing()
	terminals()
	fmt.Println("desktop ABI OK")
}
