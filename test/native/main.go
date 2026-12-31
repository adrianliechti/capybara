//go:build ignore

// A stock Linux Go program. Every operation here runs directly on Capybara.
package main

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func require(ok bool, what string) {
	if !ok {
		panic(what)
	}
}

// Consecutive short reads, a second open description and a truncate
// exercise cached data in a persistent mount and the RAM fallback.
func readRanges(f *os.File, data []byte) {
	g, err := os.OpenFile(f.Name(), os.O_RDWR, 0)
	check(err)
	defer g.Close()
	b := make([]byte, 16384)
	probe := func(at, n int) {
		k, err := f.ReadAt(b[:n], int64(at))
		check(err)
		require(k == n && bytes.Equal(b[:n], data[at:at+n]), "stale or incomplete read")
	}
	for range 2 {
		for off := 0; off+len(b) <= len(data); off += len(b) {
			probe(off, len(b))
		}
		probe(65531, 15)
	}
	// Prime an aligned range, rewrite it through another description
	// and check timestamps even when the data is unchanged.
	const at = 16 << 10
	stamp := time.Unix(42, 0)
	check(os.Chtimes(f.Name(), stamp, stamp))
	var before, after syscall.Stat_t
	check(syscall.Fstat(int(g.Fd()), &before))
	probe(at, len(b))
	_, err = g.WriteAt(data[at:at+len(b)], at)
	check(err)
	check(syscall.Fstat(int(f.Fd()), &after))
	require(before.Atim == after.Atim && before.Mode == after.Mode && before.Mtim != after.Mtim &&
		after.Ctim == after.Mtim, "identical rewrite lost file attributes")
	probe(at, len(b))
	data[at+len(b)-1] ^= 1
	_, err = g.WriteAt(data[at:at+len(b)], at)
	check(err)
	probe(at, len(b))
	probe(at-1, 3)
	probe(at+len(b)-2, 4)

	// Force reuse of whole frames. A cached address from before a
	// page fault must never alias a new anonymous mapping.
	mem, err := syscall.Mmap(-1, 0, 12<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	check(err)
	check(syscall.Madvise(mem, 14)) // MADV_HUGEPAGE
	for i := 0; i < len(mem); i += 4096 {
		mem[i] = 219
	}
	probe(0, len(b))
	probe(len(b), len(b))
	for i := 0; i < len(mem); i += 4096 {
		require(mem[i] == 219, "cached file overwrote anonymous memory")
	}
	check(syscall.Munmap(mem))
	// Read cache hits must still check the entire user destination.
	page, err := syscall.Mmap(-1, 0, 8192, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	check(err)
	page[0] = 1
	check(syscall.Mprotect(page[4096:], syscall.PROT_READ))
	_, err = syscall.Pread(int(g.Fd()), page, 0)
	require(err == syscall.EFAULT && page[0] == 1, "read crossed a protected page")
	check(syscall.Munmap(page))

	// A larger write may share one commit. If the second transfer
	// faults the first can still complete. No bytes beyond it change.
	const chunk = 64 << 10
	span, err := syscall.Mmap(-1, 0, 2*chunk, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	check(err)
	copy(span, data)
	span[chunk-1] ^= 37
	span[chunk] ^= 19
	check(syscall.Mprotect(span[chunk:], syscall.PROT_NONE))
	count, err := syscall.Pwrite(int(g.Fd()), span, 0)
	check(err)
	require(count == chunk, "failed to preserve partial overwrite")
	copy(data[:chunk], span[:chunk])
	probe(chunk-2, 4)
	check(syscall.Mprotect(span[chunk:], syscall.PROT_READ))
	count, err = syscall.Pwrite(int(g.Fd()), span, 0)
	check(err)
	require(count == len(span), "short aligned overwrite")
	copy(data, span)
	// Gather disjoint spans in reverse order with an empty middle
	// element. Positioned writes leave the shared position alone.
	vec := [...]syscall.Iovec{{Base: &span[chunk], Len: chunk}, {}, {Base: &span[0], Len: chunk}}
	vector := func(op uintptr, want int) {
		n, _, errno := syscall.Syscall6(op, g.Fd(), uintptr(unsafe.Pointer(&vec)), uintptr(len(vec)), 0, 0, 0)
		require(errno == 0 && int(n) == want, "wrong vector write count")
	}
	vector(syscall.SYS_PWRITEV, 2*chunk)
	pos, err := g.Seek(0, io.SeekCurrent)
	check(err)
	require(pos == 0, "positioned overwrite moved offset")
	copy(data[:chunk], span[chunk:])
	copy(data[chunk:], span[:chunk])
	for off := 0; off < 2*chunk; off += len(b) {
		probe(off, len(b))
	}
	// The second buffer becomes inaccessible. The regular path can
	// still write the prefix and advance the position by just its size.
	vec[0], vec[2] = vec[2], vec[0]
	check(syscall.Mprotect(span[chunk:], syscall.PROT_NONE))
	vector(syscall.SYS_WRITEV, chunk)
	pos, err = g.Seek(0, io.SeekCurrent)
	check(err)
	require(pos == chunk, "partial vector offset")
	copy(data[:chunk], span[:chunk])
	probe(chunk-2, 4)
	check(syscall.Mprotect(span[chunk:], syscall.PROT_READ))
	_, err = g.Seek(0, io.SeekStart)
	check(err)
	vector(syscall.SYS_WRITEV, 2*chunk)
	pos, err = g.Seek(0, io.SeekCurrent)
	check(err)
	require(pos == 2*chunk, "complete vector offset")
	copy(data, span)
	check(syscall.Munmap(span))
	for off := 0; off < 2*chunk; off += len(b) {
		probe(off, len(b))
	}

	for _, off := range []int{4093, 65532, 127 * 1024} {
		value := []byte("new data")
		_, err = g.WriteAt(value, int64(off))
		check(err)
		copy(data[off:], value)
		probe(off-4, len(value)+8)
	}
	// A direct write must invalidate clean pages held for another
	// description. Changing O_DIRECT on a duplicate changes both.
	probe(0, len(b))
	dup, err := unix.Dup(int(g.Fd()))
	check(err)
	_, err = unix.FcntlInt(uintptr(dup), unix.F_SETFL, unix.O_DIRECT)
	check(err)
	flags, err := unix.FcntlInt(g.Fd(), unix.F_GETFL, 0)
	check(err)
	require(flags&unix.O_DIRECT != 0, "O_DIRECT not shared")
	direct, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	check(err)
	copy(direct, data)
	direct[4] ^= 0x13
	direct[4095] ^= 0x94
	count, err = unix.Pwrite(int(g.Fd()), direct, 0)
	check(err)
	require(count == len(direct), "short direct write")
	copy(data, direct)
	probe(0, len(b))
	data[5] ^= 1
	_, err = f.WriteAt(data[5:6], 5)
	check(err)
	count, err = unix.Pread(dup, direct, 0)
	check(err)
	require(count == len(direct) && bytes.Equal(data[:len(direct)], direct), "stale direct read")
	check(unix.Munmap(direct))
	_, err = unix.FcntlInt(g.Fd(), unix.F_SETFL, 0)
	check(err)
	flags, err = unix.FcntlInt(uintptr(dup), unix.F_GETFL, 0)
	check(err)
	require(flags&unix.O_DIRECT == 0, "O_DIRECT stuck")
	check(unix.Close(dup))
	probe(0, len(b))
	probe(len(b), len(b))
	check(g.Truncate(24577))
	check(g.Truncate(int64(len(data))))
	clear(data[24577:])
	probe(24570, len(b))
	probe(len(data)-len(b), len(b))
	n, err := f.ReadAt(b, int64(len(data)-3))
	require(n == 3 && err == io.EOF, "read exposed bytes after EOF")
}

func files() {
	exe, err := os.Executable()
	check(err)
	require(exe == os.Args[0] && len(os.Args) == 1, "launcher arguments")
	require(os.Getenv("PATH") == "/bin", "PATH")
	who, err := user.Current()
	check(err)
	group, err := user.LookupGroupId(who.Gid)
	check(err)
	require(who.Username == "root" && group.Name == "root", "user database")
	host, err := os.Hostname()
	check(err)
	require(host == "capybara", "hostname")
	local, err := net.LookupHost("localhost")
	check(err)
	require(len(local) > 0 && local[0] == "127.0.0.1", "hosts file")
	entries, err := os.ReadDir("/bin")
	check(err)
	require(len(entries) == 1 && entries[0].Name() == "app", "executable missing from /bin")
	_, err = os.Stat("/private")
	require(os.IsNotExist(err), "read a shell file")
	check(os.MkdirAll("/tmp/work/sub", 0750))
	check(os.Chdir("/tmp/work/sub"))
	dir, err := os.Getwd()
	check(err)
	require(dir == "/tmp/work/sub", "getcwd")
	f, err := os.CreateTemp("..", "probe-")
	check(err)
	var byPath, byFD syscall.Statfs_t
	check(syscall.Statfs("..", &byPath))
	check(syscall.Fstatfs(int(f.Fd()), &byFD))
	require(byPath == byFD && byPath.Bsize == 4096 && byPath.Bavail > 0 && byPath.Blocks >= byPath.Bavail &&
		byPath.Ffree > 0 && byPath.Ffree <= byPath.Files && byPath.Namelen == 127, "filesystem statistics")
	var left, right = []byte("hello"), []byte("there")
	iov := [2]syscall.Iovec{{Base: &left[0], Len: 5}, {Base: &right[0], Len: 5}}
	call := func(n uintptr) {
		count, _, errno := syscall.Syscall6(n, f.Fd(), uintptr(unsafe.Pointer(&iov)), 2, 4094, 0, 0)
		require(errno == 0 && count == 10, "positioned vector I/O")
		offset, err := f.Seek(0, io.SeekCurrent)
		check(err)
		require(offset == 0, "offset changed after positioned I/O")
	}
	call(syscall.SYS_PWRITEV)
	clear(left)
	clear(right)
	call(syscall.SYS_PREADV)
	require(string(left) == "hello" && string(right) == "there", "vector data")
	preadv2 := uintptr(286)
	if runtime.GOARCH == "amd64" {
		preadv2 = 327
	}
	// The sixth register holds RWF_* flags, even on 64-bit CPUs.
	vector := func(n, at, flags uintptr) syscall.Errno {
		count, _, errno := syscall.Syscall6(n, f.Fd(), uintptr(unsafe.Pointer(&iov)), 2, at, 0, flags)
		require(errno != 0 || count == 10, "short vector")
		return errno
	}
	require(vector(preadv2+1, 0, 0x12) == 0, "pwritev2 append and dsync")
	require(vector(preadv2+1, 0, 0x30) == syscall.EINVAL, "conflicting append flags")
	require(vector(preadv2, 0, 8) == syscall.EOPNOTSUPP, "unsupported RWF_NOWAIT")
	pos, err := f.Seek(0, io.SeekCurrent)
	check(err)
	require(pos == 0, "pwritev2 changed position")
	clear(left)
	clear(right)
	require(vector(preadv2, 4104, 1) == 0 && string(left)+string(right) == "hellothere", "preadv2 data")
	require(vector(preadv2+1, ^uintptr(0), 4) == 0, "pwritev2 at file position")
	pos, err = f.Seek(0, io.SeekCurrent)
	check(err)
	require(pos == 10, "pwritev2 lost position")
	_, err = f.Seek(0, io.SeekStart)
	check(err)
	check(f.Chown(-1, 0))
	require(errors.Is(f.Chown(1, 0), syscall.EPERM), "changed file owner")
	fd := int(f.Fd())
	check(syscall.Fallocate(fd, 0, 4096, 65536))
	check(syscall.Fallocate(fd, 0, 0, 8))
	require(syscall.Fallocate(fd, 0, 0, 0) == syscall.EINVAL, "fallocate zero length")
	require(syscall.Fallocate(fd, 3, 0, 4096) == syscall.EOPNOTSUPP, "hole punch")
	st, err := f.Stat()
	check(err)
	require(st.Size() == 4096+65536, "fallocate size")
	var edge [11]byte
	_, err = f.ReadAt(edge[:], 4104)
	check(err)
	require(string(edge[:]) == "hellothere\x00", "fallocate changed data")
	name := f.Name()
	data := bytes.Repeat([]byte("large"), 33000)
	_, err = f.Write(data)
	check(err)
	_, err = f.WriteAt([]byte("hello"), 65534)
	check(err)
	copy(data[65534:], "hello")
	check(f.Truncate(int64(len(data) + 3)))
	data = append(data, 0, 0, 0)
	_, err = f.Seek(0, io.SeekStart)
	check(err)
	got, err := io.ReadAll(f)
	check(err)
	require(bytes.Equal(data, got), "file changed across a transfer boundary")
	readRanges(f, data)
	check(f.Chmod(0640))
	check(f.Sync())
	check(os.Rename(name, "../saved"))
	proc := "/proc/self/fd/" + strconv.Itoa(int(f.Fd()))
	target, err := os.Readlink(proc)
	check(err)
	require(target == "/tmp/work/saved", "open descriptor did not follow rename")
	entries, err = os.ReadDir("/proc/self/fd")
	check(err)
	found := false
	for _, e := range entries {
		if e.Type() == os.ModeSymlink && proc == "/proc/self/fd/"+e.Name() {
			found = true
		}
	}
	require(found, "descriptor missing from /proc")
	got, err = os.ReadFile(proc)
	check(err)
	require(bytes.Equal(got, data), "reopen descriptor")
	info, err := f.Stat()
	check(err)
	require(info.Size() == int64(len(data)) && info.Mode().Perm() == 0640 && !info.ModTime().IsZero(), "stat")
	list, err := os.ReadDir("..")
	check(err)
	require(len(list) == 2 && list[0].Name() == "saved" && list[1].IsDir(), "directory")
	check(os.WriteFile("../replacement", []byte("new"), 0600))
	check(os.Rename("../replacement", "../saved"))
	got, err = os.ReadFile("../saved")
	check(err)
	require(string(got) == "new", "replace")
	_, err = f.ReadAt(got, 0)
	check(err)
	require(string(got) == "lar", "old descriptor followed replacement")
	check(f.Close())
	check(os.Chdir("/"))
	check(os.RemoveAll("/tmp/work"))
	_, err = os.Stat("/tmp/work")
	require(os.IsNotExist(err), "remove tree")
	buf, err := os.ReadFile("/persistent")
	if os.IsNotExist(err) {
		check(os.WriteFile("/persistent", []byte("first"), 0600))
		// The host checks these pages after the volume has been
		// unmounted, reopened and exported.
		pages := bytes.Repeat([]byte{37}, 3*4096)
		g, err := os.OpenFile("/pages", os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0600)
		check(err)
		_, err = g.Write(pages)
		check(err)
		pages[4096]++
		for range 2 {
			_, err = g.WriteAt(pages[4096:8192], 4096)
			check(err)
		}
		check(g.Close())
		fmt.Println("fresh disk")
	} else {
		check(err)
		require(string(buf) == "first", "persistent contents")
		fmt.Println("existing disk")
	}
	fmt.Println("files ok")
}

func links() {
	const dir = "/tmp/links"
	check(os.MkdirAll(dir+"/nested", 0755))
	check(os.WriteFile(dir+"/café 1", []byte("data"), 0640))
	check(os.Symlink("../café 1", dir+"/nested/file"))
	check(os.Symlink(dir+"/nested", dir+"/abs"))
	got, err := os.ReadFile(dir + "/abs/file")
	check(err)
	require(string(got) == "data", "symlink data")
	target, err := os.Readlink(dir + "/abs/file")
	check(err)
	require(target == "../café 1", "readlink")
	fi, err := os.Lstat(dir + "/abs/file")
	check(err)
	require(fi.Mode()&os.ModeSymlink != 0, "lstat symlink")
	when := time.Unix(1700000001, 3456789)
	check(os.Chtimes(dir+"/abs/file", when, when))
	fi, err = os.Stat(dir + "/café 1")
	check(err)
	require(when.Equal(fi.ModTime()), "utimensat")
	metadata(dir+"/abs/file", when)
	_, err = os.Stat(dir + "/missing/../abs")
	require(errors.Is(err, syscall.ENOENT), "missing intermediate directory")
	_, err = os.Stat(dir + "/café 1/../abs")
	require(errors.Is(err, syscall.ENOTDIR), "path through regular file")
	_, err = os.Stat(dir + "/café 1/")
	require(errors.Is(err, syscall.ENOTDIR), "trailing slash")
	check(os.Symlink("cycle", dir+"/cycle"))
	_, err = os.Stat(dir + "/cycle")
	require(errors.Is(err, syscall.ELOOP), "symlink cycle")
	check(os.Symlink("new", dir+"/dangling"))
	check(os.WriteFile(dir+"/dangling", []byte("new"), 0600))
	root, err := os.OpenRoot(dir)
	check(err)
	got, err = root.ReadFile("nested/file")
	check(err)
	require(string(got) == "data", "relative link in os.Root")
	_, err = root.Open("abs/file")
	require(err != nil, "os.Root followed an absolute symlink")
	check(root.Close())
	f, err := os.OpenFile(dir+"/new", os.O_RDWR, 0)
	check(err)
	check(os.Remove(dir + "/new"))
	_, err = os.Stat(dir + "/new")
	require(errors.Is(err, syscall.ENOENT), "unlinked file still visible")
	_, err = f.WriteAt([]byte("N"), 0)
	check(err)
	got, err = io.ReadAll(f)
	check(err)
	require(string(got) == "New", "unlinked file changed")
	check(f.Close())
	check(os.RemoveAll(dir))
	check(os.Mkdir(dir, 0755))
	old, err := os.Open(dir)
	check(err)
	check(os.Remove(dir))
	check(os.Mkdir(dir, 0755))
	removed, err := old.Stat()
	check(err)
	replacement, err := os.Stat(dir)
	check(err)
	require(!os.SameFile(removed, replacement), "reused an open directory")
	_, err = syscall.Openat(int(old.Fd()), "new", syscall.O_CREAT|syscall.O_WRONLY, 0600)
	require(errors.Is(err, syscall.ENOENT), "created file in a removed directory")
	check(old.Close())
	check(os.Remove(dir))
	fmt.Println("paths ok")
}

func metadata(name string, when time.Time) {
	path, err := syscall.BytePtrFromString(name)
	check(err)
	statx := uintptr(291)
	if runtime.GOARCH == "amd64" {
		statx = 332
		var link syscall.Stat_t
		_, _, errno := syscall.Syscall(6, uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&link)), 0)
		require(errno == 0 && link.Mode&syscall.S_IFMT == syscall.S_IFLNK, "AMD64 lstat")
	}
	var st [32]uint64
	get := func(fd uintptr, name *byte, flags, mask uintptr) syscall.Errno {
		_, _, errno := syscall.Syscall6(statx, fd, uintptr(unsafe.Pointer(name)), flags, mask, uintptr(unsafe.Pointer(&st)), 0)
		return errno
	}
	const cwd = ^uintptr(99)
	require(get(cwd, path, 0x100, 0x7ff) == 0 && st[3]>>32&syscall.S_IFMT == syscall.S_IFLNK, "statx nofollow")
	check(os.Chown(name, 0, -1))
	require(get(cwd, path, 0, 0xfff) == 0, "statx")
	require(st[0] == 0x7ff|4096<<32 && st[2] == 1 && st[3]>>32 == syscall.S_IFREG|0640 &&
		st[5] == 4 && st[6] == 1 && st[10] == 0 && st[11] == 0 && st[14] == uint64(when.Unix()) &&
		st[15] == uint64(when.Nanosecond()), "statx metadata")
	pathStat := st
	f, err := os.Open(name)
	check(err)
	st = [32]uint64{}
	require(get(f.Fd(), nil, 0x1000, 0) == 0 && st == pathStat, "statx empty path")
	check(f.Close())
	require(get(cwd, path, 0x6000, 0) == syscall.EINVAL, "statx sync flags")
	require(get(cwd, path, 0, 1<<31) == syscall.EINVAL, "statx reserved bit")
}

func mappings() {
	const page = 4096
	data := bytes.Repeat([]byte{0x5a}, 4*page-3)
	data[page], data[2*page], data[3*page] = 1, 2, 3
	check(os.WriteFile("/tmp/mapped", data, 0600))
	f, err := os.Open("/tmp/mapped")
	check(err)
	b, err := syscall.Mmap(int(f.Fd()), page, 3*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE)
	check(err)
	check(f.Close())
	require(b[0] == 1 && b[len(b)-1] == 0, "nonzero mmap offset or tail")
	b[0] = 77
	got, err := os.ReadFile("/tmp/mapped")
	check(err)
	require(bytes.Equal(data, got), "MAP_PRIVATE changed the file")
	check(os.Remove("/tmp/mapped"))
	check(syscall.Madvise(b[:page], syscall.MADV_DONTNEED))
	require(b[0] == 1, "madvise lost private file source")
	// Split the virtual mapping and fault the right side in again.
	_, _, e := syscall.Syscall(syscall.SYS_MUNMAP, uintptr(unsafe.Pointer(&b[page])), page, 0)
	require(e == 0, "partial munmap")
	check(syscall.Madvise(b[2*page:], syscall.MADV_DONTNEED))
	require(b[2*page] == 3 && b[0] == 1, "split mapping")
	check(syscall.Munmap(b))

	exe, err := os.Open("/proc/self/exe")
	check(err)
	b, err = syscall.Mmap(int(exe.Fd()), 0, page, syscall.PROT_READ, syscall.MAP_PRIVATE)
	check(err)
	check(exe.Close())
	require(string(b[:4]) == "\x7fELF", "mapped executable")
	_, _, e = syscall.Syscall6(syscall.SYS_MREMAP, uintptr(unsafe.Pointer(&b[0])), page, 2*page, 1, 0, 0)
	require(e == syscall.EOPNOTSUPP && b[1] == 'E', "remap file mapping")
	check(syscall.Munmap(b))
	remap()
	fmt.Println("mappings ok")
}

func remap() {
	// Reserve an extra page after the range so growth has to move it.
	// Use the pointer interfaces throughout. The slice interfaces
	// remember the original mapping, which we resize in pieces.
	const page, block = 4096, 2 << 20
	const old, size = block + 2*page, block + 5*page
	addr, err := unix.MmapPtr(-1, 0, nil, old+page, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	check(err)
	b := unsafe.Slice((*byte)(addr), old+page)
	check(syscall.Madvise(b[:block], syscall.MADV_HUGEPAGE))
	b[0], b[block-1], b[old-1], b[old] = 7, 8, 9, 10
	resize := func(at unsafe.Pointer, from, to uintptr, flags int, errno error) unsafe.Pointer {
		result, got := unix.MremapPtr(at, from, nil, to, flags)
		require(got == errno, fmt.Sprintf("mremap %v, expected %v", got, errno))
		return result
	}
	resize(addr, old, size, 0, syscall.ENOMEM)
	resize(unsafe.Add(addr, 1), old, size, unix.MREMAP_MAYMOVE, syscall.EINVAL)
	require(b[0] == 7 && b[old-1] == 9, "failed mremap lost data")
	moved := resize(addr, old, size, unix.MREMAP_MAYMOVE, nil)
	require(moved != addr && b[old] == 10, "mremap replaced next page")
	var vec [size / page]byte
	_, _, e := syscall.Syscall(syscall.SYS_MINCORE, uintptr(addr), page, uintptr(unsafe.Pointer(&vec[0])))
	require(e == syscall.ENOMEM, "mremap retained old translation")
	_, _, e = syscall.Syscall(syscall.SYS_MINCORE, uintptr(moved), size, uintptr(unsafe.Pointer(&vec[0])))
	require(e == 0 && vec[0] == 1 && vec[block/page] == 0 && vec[old/page-1] == 1 && vec[old/page] == 0, "mremap residency")
	b = unsafe.Slice((*byte)(moved), size)
	require(b[0] == 7 && b[block-1] == 8 && b[old-1] == 9 && b[size-1] == 0, "mremap data")
	require(resize(moved, size, page, 0, nil) == moved, "mremap shrink")
	require(resize(moved, page, size, 0, nil) == moved && b[0] == 7 && b[old-1] == 0, "mremap in place")
	check(unix.MunmapPtr(moved, size))
	check(unix.MunmapPtr(unsafe.Add(addr, old), page))
}

func fileLocks() {
	const getOFD, setOFD = 36, 37
	a, err := syscall.Open("/tmp/locked", syscall.O_CREAT|syscall.O_RDWR, 0600)
	check(err)
	defer syscall.Unlink("/tmp/locked")
	b, err := syscall.Open("/tmp/locked", syscall.O_RDWR, 0)
	check(err)
	defer syscall.Close(b)
	lock := syscall.Flock_t{Type: syscall.F_WRLCK, Start: 24, Len: -8}
	check(syscall.FcntlFlock(uintptr(a), syscall.F_SETLK, &lock))
	query := syscall.Flock_t{Type: syscall.F_RDLCK}
	check(syscall.FcntlFlock(uintptr(b), getOFD, &query))
	require(query.Type == syscall.F_WRLCK && query.Start == 16 && query.Len == 8 && int(query.Pid) == os.Getpid(), "record lock range")
	dup, err := syscall.Dup(a)
	check(err)
	check(syscall.Close(dup)) // any close drops the process lock
	check(syscall.FcntlFlock(uintptr(a), setOFD, &lock))
	check(syscall.Flock(a, syscall.LOCK_EX))
	dup, err = syscall.Dup(a)
	check(err)
	check(syscall.Close(a)) // both locks follow the open description
	query = syscall.Flock_t{Type: syscall.F_WRLCK}
	check(syscall.FcntlFlock(uintptr(b), syscall.F_GETLK, &query))
	require(query.Pid == -1 && query.Type == syscall.F_WRLCK, "OFD lock owner")
	require(syscall.FcntlFlock(uintptr(b), setOFD, &lock) == syscall.EAGAIN, "OFD conflict")
	require(syscall.Flock(b, syscall.LOCK_EX|syscall.LOCK_NB) == syscall.EAGAIN, "flock conflict")
	check(syscall.Close(dup))
	check(syscall.FcntlFlock(uintptr(b), setOFD, &lock))
	check(syscall.Flock(b, syscall.LOCK_EX|syscall.LOCK_NB))
}

func selectPair(rd, wr int) {
	// Select uses the legacy timeval on AMD64 and pselect6 on ARM64.
	bit := int64(1) << (rd % 64)
	var read, write, except syscall.FdSet
	read.Bits[rd/64] = bit
	timeout := syscall.Timeval{Usec: 1000}
	n, err := syscall.Select(rd+1, &read, nil, nil, &timeout)
	check(err)
	require(n == 0 && read.Bits[rd/64] == 0, "select timeout")
	read.Bits[rd/64], write.Bits[rd/64], except.Bits[rd/64] = bit, bit, bit
	_, err = syscall.Write(wr, []byte("z"))
	check(err)
	timeout = syscall.Timeval{}
	n, err = syscall.Select(rd+1, &read, &write, &except, &timeout)
	check(err)
	require(n == 2 && read.Bits[rd/64] == bit && write.Bits[rd/64] == bit && except.Bits[rd/64] == 0, "select ready sets")
	var data [1]byte
	_, err = syscall.Read(rd, data[:])
	check(err)
	require(data[0] == 'z', "select lost data")
}

func eventSets() {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC|syscall.SOCK_NONBLOCK, 0)
	check(err)
	rd, wr := pair[0], pair[1]
	defer syscall.Close(wr)
	cred, err := syscall.GetsockoptUcred(rd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	check(err)
	require(int(cred.Pid) == os.Getpid(), "socket pair peer")
	domain, err := syscall.GetsockoptInt(wr, syscall.SOL_SOCKET, syscall.SO_DOMAIN)
	check(err)
	require(domain == syscall.AF_UNIX, "socket pair domain")
	selectPair(rd, wr)
	a, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	check(err)
	defer syscall.Close(a)
	b, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	check(err)
	defer syscall.Close(b)
	event := syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLOUT | 1<<31, Fd: 42}
	check(syscall.EpollCtl(a, syscall.EPOLL_CTL_ADD, rd, &event))
	for _, want := range []uint32{syscall.EPOLLOUT, syscall.EPOLLIN | syscall.EPOLLOUT} {
		if want&syscall.EPOLLIN != 0 {
			_, err = syscall.Write(wr, []byte("x"))
			check(err)
		}
		var events [1]syscall.EpollEvent
		n, err := syscall.EpollWait(a, events[:], 0)
		check(err)
		require(n == 1 && events[0].Events == want, "epoll edge readiness")
	}
	check(syscall.EpollCtl(a, syscall.EPOLL_CTL_DEL, rd, nil))
	event.Events = syscall.EPOLLIN | syscall.EPOLLONESHOT
	for _, ep := range []int{a, b} {
		check(syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, rd, &event))
	}
	wait := func(ep, want int) {
		var events [2]syscall.EpollEvent
		n, err := syscall.EpollWait(ep, events[:], 0)
		check(err)
		require(n == want && (n == 0 || events[0].Fd == 42 && events[0].Events&syscall.EPOLLIN != 0), "epoll delivery")
	}
	wait(a, 1)
	wait(a, 0)
	check(syscall.EpollCtl(a, syscall.EPOLL_CTL_MOD, rd, &event))
	dup, err := syscall.Dup(rd)
	check(err)
	check(syscall.Close(rd))
	wait(a, 1)
	wait(b, 1)
	var buf [8]byte
	n, err := syscall.Read(dup, buf[:])
	check(err)
	require(n == 1 && buf[0] == 'x', "socket pair data")
	check(syscall.Shutdown(wr, syscall.SHUT_WR))
	n, err = syscall.Read(dup, buf[:])
	check(err)
	require(n == 0, "socket pair EOF")
	const closeRange = 436
	_, _, e := syscall.Syscall(closeRange, uintptr(dup), uintptr(dup), 4)
	require(e == 0, "close_range CLOEXEC")
	flags, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(dup), syscall.F_GETFD, 0)
	require(e == 0 && flags == syscall.FD_CLOEXEC, "range flags")
	_, _, e = syscall.Syscall(closeRange, uintptr(dup), uintptr(dup), 0)
	require(e == 0 && syscall.Close(dup) == syscall.EBADF, "close_range")
	wait(a, 0)
	wait(b, 0)

	// A blocking eventfd read must let other threads run. Semaphore
	// mode consumes exactly one unit even if the writer posts two.
	fd, _, e := syscall.Syscall(syscall.SYS_EVENTFD2, 0, syscall.O_CLOEXEC|1, 0)
	require(e == 0, "eventfd")
	defer syscall.Close(int(fd))
	done := make(chan error, 1)
	go func() {
		time.Sleep(10 * time.Millisecond)
		_, err := syscall.Write(int(fd), []byte{2, 0, 0, 0, 0, 0, 0, 0})
		done <- err
	}()
	for range 2 {
		n, err = syscall.Read(int(fd), buf[:])
		check(err)
		require(n == 8 && binary.LittleEndian.Uint64(buf[:]) == 1, "eventfd semaphore")
	}
	check(<-done)
	event.Events = syscall.EPOLLIN | 1<<31
	check(syscall.EpollCtl(a, syscall.EPOLL_CTL_ADD, int(fd), &event))
	for range 3 {
		_, err = syscall.Write(int(fd), []byte{1, 0, 0, 0, 0, 0, 0, 0})
		check(err)
		wait(a, 1)
		wait(a, 0)
	}
}

// A runtime preemption signal may interrupt a blocking readiness call.
func pipeCall(call func() (int, error)) int {
	for {
		n, err := call()
		if err != syscall.EINTR {
			check(err)
			return n
		}
	}
}

// Use blocking descriptors directly so both the pipe waits and the
// readiness calls run in the kernel, without Go's nonblocking poller.
func pipeWaits() {
	var fds [2]int
	check(syscall.Pipe2(fds[:], syscall.O_CLOEXEC))
	rd, wr := fds[0], fds[1]
	defer syscall.Close(rd)
	defer syscall.Close(wr)
	done := make(chan struct{})
	for _, op := range []string{"read", "select", "ppoll", "epoll", "splice"} {
		go func() {
			time.Sleep(5 * time.Millisecond)
			n, err := syscall.Write(wr, []byte{42})
			check(err)
			require(n == 1, "short pipe write")
			done <- struct{}{}
		}()
		src := rd
		switch op {
		case "select":
			var set syscall.FdSet
			n := pipeCall(func() (int, error) {
				timeout := syscall.Timeval{Sec: 3}
				set.Bits[rd/64] = 1 << (rd % 64)
				return syscall.Select(rd+1, &set, nil, nil, &timeout)
			})
			require(n == 1 && set.Bits[rd/64] != 0, "pipe select")
		case "ppoll":
			for {
				poll := uint64(rd) | 1<<32
				timeout := syscall.Timespec{Sec: 3}
				n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&poll)), 1, uintptr(unsafe.Pointer(&timeout)), 0, 8, 0)
				if e != syscall.EINTR {
					require(e == 0 && n == 1 && poll>>48 == 1, "pipe ppoll")
					break
				}
			}
		case "epoll":
			ep, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
			check(err)
			defer syscall.Close(ep)
			check(syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, rd, &syscall.EpollEvent{Events: syscall.EPOLLIN, Fd: 42}))
			var events [1]syscall.EpollEvent
			n := pipeCall(func() (int, error) { return syscall.EpollWait(ep, events[:], 3000) })
			require(n == 1 && events[0].Fd == 42, "pipe epoll")
		case "splice":
			var dst [2]int
			check(syscall.Pipe2(dst[:], syscall.O_CLOEXEC))
			defer syscall.Close(dst[0])
			defer syscall.Close(dst[1])
			n := pipeCall(func() (int, error) {
				count, err := syscall.Splice(rd, nil, dst[1], nil, 1, 0)
				return int(count), err
			})
			require(n == 1, "pipe splice")
			src = dst[0]
		}
		var b [1]byte
		n := pipeCall(func() (int, error) { return syscall.Read(src, b[:]) })
		require(n == 1 && b[0] == 42, "pipe "+op+" lost data")
		<-done
	}

	// Also wake a writer after making space in a full pipe.
	full := bytes.Repeat([]byte{19}, 4096)
	n, err := syscall.Write(wr, full)
	check(err)
	require(n == len(full), "pipe fill")
	go func() {
		time.Sleep(5 * time.Millisecond)
		var b [4096]byte
		n, err := syscall.Read(rd, b[:])
		check(err)
		require(n == len(b) && bytes.Equal(b[:], full), "pipe drain")
		done <- struct{}{}
	}()
	n = pipeCall(func() (int, error) { return syscall.Write(wr, []byte{23}) })
	require(n == 1, "blocked pipe write")
	<-done
	var b [1]byte
	n, err = syscall.Read(rd, b[:])
	check(err)
	require(n == 1 && b[0] == 23, "lost blocked write")
}

func pipes() {
	pipeWaits()
	r, w, err := os.Pipe()
	check(err)
	data := bytes.Repeat([]byte("pipe"), 10000)
	done := make(chan error, 1)
	go func() {
		_, e := w.Write(data)
		w.Close()
		done <- e
	}()
	got, err := io.ReadAll(r)
	check(err)
	check(r.Close())
	check(<-done)
	require(bytes.Equal(data, got), "pipe")
	// Backpressure after an atomic pipe write must create another
	// writable edge even if the pipe had a small amount of free space.
	r, w, err = os.Pipe()
	check(err)
	defer r.Close()
	defer w.Close()
	check(w.SetWriteDeadline(time.Now().Add(2 * time.Second)))
	_, err = w.Write([]byte{0})
	check(err)
	go func() { _, err := w.Write(make([]byte, 4096)); done <- err }()
	var poll = [2]uint64{uint64(r.Fd()) | 1<<32, 10001 | 1<<32}
	zero := syscall.Timespec{}
	n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&poll[0])), 2, uintptr(unsafe.Pointer(&zero)), 0, 8, 0)
	require(e == 0 && n == 2 && poll[0]>>48 == 1 && poll[1]>>48 == 0x20, "ppoll")
	time.Sleep(10 * time.Millisecond)
	_, err = io.ReadFull(r, make([]byte, 1))
	check(err)
	check(<-done)
	_, err = io.ReadFull(r, make([]byte, 4096))
	check(err)
	fmt.Println("pipes ok")
}

func serveChild() {
	sid, _, e := syscall.RawSyscall(syscall.SYS_GETSID, 0, 0, 0)
	require(e == 0 && int(sid) == os.Getpid(), "setsid")
	var death uint32
	_, _, e = syscall.RawSyscall(syscall.SYS_PRCTL, 2, uintptr(unsafe.Pointer(&death)), 0)
	require(e == 0 && death == uint32(syscall.SIGKILL), "parent-death signal")
	f := os.NewFile(3, "inherited listener")
	ln, err := net.FileListener(f)
	check(err)
	check(f.Close())
	c, err := ln.Accept()
	check(err)
	check(ln.Close())
	_, err = io.WriteString(c, "from child")
	check(err)
	check(c.Close())
}

// A listener can survive exec through os/exec.ExtraFiles. The two
// processes use the same private loopback interface.
func inheritedListener() {
	ln, err := net.Listen("tcp", ":0")
	check(err)
	addr := ln.Addr().String()
	f, err := ln.(*net.TCPListener).File()
	check(err)
	cmd := exec.Command(os.Args[0], "serve")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.ExtraFiles = []*os.File{f}
	cmd.Stderr = os.Stderr
	check(cmd.Start())
	check(f.Close())
	check(ln.Close())
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	check(err)
	check(c.SetReadDeadline(time.Now().Add(5 * time.Second)))
	got, err := io.ReadAll(c)
	check(err)
	check(c.Close())
	check(cmd.Wait())
	require(string(got) == "from child", "inherited TCP listener")
}

func https() {
	body := bytes.Repeat([]byte("caps"), 32000)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, err := w.Write(body)
		check(err)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 8 * time.Second
	for i := range 3 {
		resp, err := client.Get(server.URL)
		check(err)
		got, err := io.ReadAll(resp.Body)
		check(err)
		check(resp.Body.Close())
		require(resp.StatusCode == 200 && resp.ProtoMajor == 2 && bytes.Equal(got, body), "HTTPS response")
		if i > 0 {
			require(resp.TLS != nil && resp.TLS.HandshakeComplete, "TLS session")
		}
	}
	fmt.Println("https ok")
}

// A descriptor in transit keeps the open description alive. MSG_PEEK
// gives a new descriptor without consuming that reference.
func passFile(kind int) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, kind, 0)
	check(err)
	defer syscall.Close(pair[0])
	defer syscall.Close(pair[1])
	send := func(fd int) error {
		return syscall.Sendmsg(pair[0], []byte("x"), syscall.UnixRights(fd), nil, 0)
	}
	require(send(-1) == syscall.EBADF, "accepted bad descriptor")
	require(send(pair[1]) == syscall.EOPNOTSUPP, "allowed socket reference cycle")
	f, err := os.CreateTemp("", "in-transit")
	check(err)
	check(os.Remove(f.Name()))
	_, err = f.WriteString("ab")
	check(err)
	_, err = f.Seek(0, 0)
	check(err)
	check(send(int(f.Fd())))
	check(f.Close())
	var data [1]byte
	control := make([]byte, syscall.CmsgSpace(4))
	for i, flags := range []int{syscall.MSG_PEEK, syscall.MSG_CMSG_CLOEXEC} {
		n, size, _, _, err := syscall.Recvmsg(pair[1], data[:], control, flags)
		check(err)
		require(n == 1 && data[0] == 'x', "file message")
		records, err := syscall.ParseSocketControlMessage(control[:size])
		check(err)
		require(len(records) == 1, "missing control message")
		fds, err := syscall.ParseUnixRights(&records[0])
		check(err)
		require(len(fds) == 1, "wrong descriptor count")
		fd := fds[0]
		got, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		require(errno == 0 && int(got) == i, "received FD_CLOEXEC")
		n, err = syscall.Read(fd, data[:])
		check(err)
		require(n == 1 && data[0] == "ab"[i], "received file lost its offset")
		check(syscall.Close(fd))
	}

	// Dropping ancillary data must release the queued writer so the pipe
	// reader sees EOF. Repeat beyond the size of the control record pool.
	for range 70 {
		var pipe [2]int
		check(syscall.Pipe2(pipe[:], syscall.O_NONBLOCK))
		check(send(pipe[1]))
		check(syscall.Close(pipe[1]))
		_, err = syscall.Read(pipe[0], data[:])
		require(err == syscall.EAGAIN, "lost queued writer")
		n, err := syscall.Read(pair[1], data[:])
		check(err)
		require(n == 1, "missing message")
		n, err = syscall.Read(pipe[0], data[:])
		check(err)
		require(n == 0, "leaked queued writer")
		check(syscall.Close(pipe[0]))
	}
}

func unixSockets() {
	for _, kind := range []int{syscall.SOCK_STREAM, syscall.SOCK_DGRAM, syscall.SOCK_SEQPACKET} {
		passFile(kind)
	}
	const name = "/tmp/server.sock"
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: name, Net: "unix"})
	check(err)
	ln.SetUnlinkOnClose(false)
	fi, err := os.Stat(name)
	check(err)
	require(fi.Mode()&os.ModeSocket != 0, "Unix socket mode")
	_, err = os.Open(name)
	require(errors.Is(err, syscall.ENXIO), "read a socket as a file")
	check(os.Rename(name, name+".moved"))
	check(os.Symlink(name+".moved", name))
	child := exec.Command("/proc/self/exe", "dial", name)
	check(child.Start())
	check(ln.SetDeadline(time.Now().Add(5 * time.Second)))
	conn, err := ln.AcceptUnix()
	check(err)
	raw, err := conn.SyscallConn()
	check(err)
	check(raw.Control(func(fd uintptr) {
		cred, err := syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		check(err)
		require(int(cred.Pid) == child.Process.Pid, "Unix peer credentials")
	}))
	check(os.Remove(name))
	check(os.Remove(name + ".moved"))
	next, err := net.Listen("unix", name)
	check(err)
	check(ln.Close())
	check(next.Close())
	_, err = conn.Write([]byte("ping"))
	check(err)
	got, err := io.ReadAll(conn)
	check(err)
	require(string(got) == "pong", "connection lost after unlink")
	check(conn.Close())
	check(child.Wait())

	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	check(err)
	defer syscall.Close(pair[0])
	defer syscall.Close(pair[1])
	for _, msg := range []string{"first", "two"} {
		_, err = syscall.Write(pair[0], []byte(msg))
		check(err)
	}
	var b [3]byte
	n, _, flags, _, err := syscall.Recvmsg(pair[1], b[:], nil, syscall.MSG_TRUNC)
	check(err)
	require(n == 5 && flags&syscall.MSG_TRUNC != 0 && string(b[:]) == "fir", "Unix MSG_TRUNC")
	n, err = syscall.Read(pair[1], b[:])
	check(err)
	require(n == 3 && string(b[:]) == "two", "Unix message boundary")
	fmt.Println("Unix sockets ok")
}

func deferredAccept() {
	open := func(flags int) int {
		fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|flags, 0)
		check(err)
		return fd
	}
	listener := open(syscall.SOCK_NONBLOCK)
	defer syscall.Close(listener)
	buffers := func(fd, send int) {
		tx, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_SNDBUF)
		check(err)
		rx, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF)
		check(err)
		require(tx == send && rx == 128<<10, "incorrect TCP capacities")
	}
	buffers(listener, 32<<10)
	for _, opt := range []int{syscall.SO_SNDBUF, syscall.SO_RCVBUF} {
		err := syscall.SetsockoptInt(listener, syscall.SOL_SOCKET, opt, 4096)
		require(err == syscall.ENOPROTOOPT, "unsupported TCP buffer resize")
	}
	check(syscall.SetsockoptInt(listener, syscall.IPPROTO_TCP, syscall.TCP_DEFER_ACCEPT, 30))
	value, err := syscall.GetsockoptInt(listener, syscall.IPPROTO_TCP, syscall.TCP_DEFER_ACCEPT)
	check(err)
	require(value == 30, "TCP_DEFER_ACCEPT")
	check(syscall.Bind(listener, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))
	check(syscall.Listen(listener, 2))
	addr, err := syscall.Getsockname(listener)
	check(err)
	first, second := open(0), open(0)
	defer syscall.Close(first)
	defer syscall.Close(second)
	check(syscall.Connect(first, addr))
	_, _, err = syscall.Accept(listener)
	require(err == syscall.EAGAIN, "accepted before first data")
	check(syscall.Connect(second, addr))
	_, err = syscall.Write(second, []byte("x"))
	check(err)
	peer, _, err := syscall.Accept(listener)
	check(err)
	defer syscall.Close(peer)
	info := func(fd int, state byte, n uint32) {
		buf := [128]byte{1: 0xaa}
		size := n
		_, _, e := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), syscall.IPPROTO_TCP,
			syscall.TCP_INFO, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)), 0)
		require(e == 0 && size == min(n, 104) && buf[0] == state && (n != 1 || buf[1] == 0xaa), "TCP_INFO")
	}
	info(listener, 10, 128)
	info(peer, 1, 1)
	buffers(second, 128<<10)
	buffers(peer, 128<<10)
	var b [1]byte
	n, err := syscall.Read(peer, b[:])
	check(err)
	require(n == 1 && b[0] == 'x', "accept blocked behind an idle client")
	check(syscall.Shutdown(second, syscall.SHUT_WR))
	info(peer, 8, 128)
	check(syscall.Shutdown(first, syscall.SHUT_WR))
	ended, _, err := syscall.Accept(listener)
	check(err)
	check(syscall.Close(ended))
}

func sockets() {
	deferredAccept()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	check(err)
	for _, key := range []int{syscall.SO_REUSEADDR, syscall.SO_BROADCAST} {
		for _, v := range []int{0, 1, 0} {
			check(syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, key, v))
			got, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, key)
			check(err)
			require(got == v, "UDP socket option")
		}
	}
	check(syscall.Close(fd))
	ln, err := net.Listen("tcp4", "localhost:0")
	check(err)
	defer ln.Close()
	data := bytes.Repeat([]byte("hello"), 25000)
	done := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			defer conn.Close()
			var got []byte
			got, err = io.ReadAll(conn)
			if err == nil {
				require(bytes.Equal(data, got), "TCP payload")
				_, err = conn.Write([]byte("ack"))
			}
		}
		done <- err
	}()
	conn, err := net.DialTimeout("tcp4", ln.Addr().String(), time.Second)
	check(err)
	check(conn.(*net.TCPConn).SetKeepAliveConfig(net.KeepAliveConfig{Enable: true, Idle: 3 * time.Second, Interval: time.Second, Count: 3}))
	check(conn.SetDeadline(time.Now().Add(3 * time.Second)))
	parts := net.Buffers{data[:5], data[5:]}
	_, err = parts.WriteTo(conn)
	check(err)
	check(conn.(*net.TCPConn).CloseWrite())
	reply, err := io.ReadAll(conn)
	check(err)
	require(string(reply) == "ack", "TCP reply")
	check(<-done)
	check(conn.(*net.TCPConn).CloseRead())
	conn.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	check(err)
	defer udp.Close()
	u, err := net.DialUDP("udp4", nil, udp.LocalAddr().(*net.UDPAddr))
	check(err)
	defer u.Close()
	_, _, err = u.WriteMsgUDP([]byte("message"), nil, nil)
	check(err)
	buf := make([]byte, 4)
	raw, err := udp.SyscallConn()
	check(err)
	check(raw.Control(func(fd uintptr) {
		var pending uint32
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCINQ, uintptr(unsafe.Pointer(&pending)))
		require(e == 0 && pending == 7, "UDP queue size")
		n, _, err := syscall.Recvfrom(int(fd), buf, syscall.MSG_PEEK|syscall.MSG_TRUNC)
		check(err)
		require(n == 7 && string(buf) == "mess", "peek datagram")
		clear(buf)
	}))
	check(udp.SetReadDeadline(time.Now().Add(time.Second)))
	n, _, flags, from, err := udp.ReadMsgUDP(buf, nil)
	check(err)
	require(from.String() == u.LocalAddr().String() && n == 4 && string(buf) == "mess" && flags&syscall.MSG_TRUNC != 0, "UDP")
	check(udp.SetReadDeadline(time.Now().Add(10 * time.Millisecond)))
	_, _, err = udp.ReadFromUDP(buf)
	require(errors.Is(err, os.ErrDeadlineExceeded), "UDP deadline")
	inheritedListener()
	fmt.Println("network ok")
}

// A fork child has a single surviving thread. Until exec it can only
// make raw system calls, never take locks in Go's runtime.
func fork() {
	const page = 4096
	shared, err := syscall.Mmap(-1, 0, 3*page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_SHARED)
	check(err)
	shared[8] = 21
	word := uintptr(unsafe.Pointer(&shared[0]))
	timeout := syscall.Timespec{Sec: 10}
	f, err := os.Create("/tmp/fork")
	check(err)
	fd := f.Fd()
	data := [5]byte{'h', 'e', 'l', 'l', 'o'}
	ptr := uintptr(unsafe.Pointer(&data[0]))
	var parent, child uint32
	childPtr := uintptr(unsafe.Pointer(&child))
	var fourth, fifth uintptr
	if runtime.GOARCH == "amd64" {
		fourth = childPtr
	} else {
		fifth = childPtr
	}
	const flags = uintptr(syscall.SIGCHLD) | syscall.CLONE_PARENT_SETTID | syscall.CLONE_CHILD_SETTID | syscall.CLONE_CHILD_CLEARTID
	pid, _, errNo := syscall.RawSyscall6(syscall.SYS_CLONE, flags, 0, uintptr(unsafe.Pointer(&parent)), fourth, fifth, 0)
	if pid == 0 {
		tid, _, _ := syscall.RawSyscall(syscall.SYS_GETTID, 0, 0, 0)
		if parent != 0 || uintptr(child) != tid {
			syscall.RawSyscall(syscall.SYS_EXIT, 24, 0, 0)
		}
		// Split only the child's mapping. This child faults in the last
		// page for the first time, after fork and after the split.
		_, _, code := syscall.RawSyscall(syscall.SYS_MUNMAP, word+page, page, 0)
		if code != 0 || shared[8] != 21 {
			syscall.RawSyscall(syscall.SYS_EXIT, 25, 0, 0)
		}
		shared[8], shared[2*page] = 42, 73
		_, _, code = syscall.RawSyscall6(syscall.SYS_FUTEX, word, 0, 0, uintptr(unsafe.Pointer(&timeout)), 0, 0)
		if code != 0 {
			syscall.RawSyscall(syscall.SYS_EXIT, 26, 0, 0)
		}
		data[0] = 'H'
		syscall.RawSyscall(syscall.SYS_WRITE, fd, ptr, uintptr(len(data)))
		syscall.RawSyscall(syscall.SYS_EXIT, 23, 0, 0)
		for {
		}
	}
	if errNo != 0 {
		panic(errNo)
	}
	until := time.Now().Add(8 * time.Second)
	for {
		n, _, code := syscall.Syscall6(syscall.SYS_FUTEX, word, 129, 1, 0, 0, 0)
		require(code == 0 && n == 0, "private futex woke a child")
		n, _, code = syscall.Syscall6(syscall.SYS_FUTEX, word, 3, 0, 1, word+4, 0)
		require(code == 0 && time.Now().Before(until), "shared futex requeue")
		if n == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// The child moves to a private word belonging to the parent, then
	// back to the shared mapping. No old key may still wake the child.
	private := uintptr(unsafe.Pointer(&parent))
	for _, move := range [][2]uintptr{{word + 4, private}, {private, word}} {
		n, _, code := syscall.Syscall6(syscall.SYS_FUTEX, move[0], 3, 0, 1, move[1], 0)
		require(code == 0 && n == 1, "cross-process futex requeue")
		n, _, code = syscall.Syscall6(syscall.SYS_FUTEX, move[0], 1, 1, 0, 0, 0)
		require(code == 0 && n == 0, "woke requeued child at old address")
	}
	woken, _, code := syscall.Syscall6(syscall.SYS_FUTEX, word, 1, 1, 0, 0, 0)
	require(code == 0 && woken == 1, "shared futex wake")
	var status syscall.WaitStatus
	n, err := syscall.Wait4(int(pid), &status, 0, nil)
	check(err)
	require(uintptr(parent) == pid && child == 0, "fork TID stores")
	require(n == int(pid) && status.ExitStatus() == 23 && string(data[:]) == "hello", "fork exit or memory")
	check(syscall.Mprotect(shared, syscall.PROT_READ))
	require(shared[8] == 42 && shared[page] == 0 && shared[2*page] == 73, "shared memory after fork")
	check(syscall.Madvise(shared, syscall.MADV_DONTNEED))
	require(shared[8] == 42 && shared[2*page] == 73, "shared memory after madvise")
	check(syscall.Munmap(shared))
	offset, err := f.Seek(0, io.SeekCurrent)
	check(err)
	require(offset == 5, "fork offset")
	check(f.Close())
	read, err := os.ReadFile("/tmp/fork")
	check(err)
	require(string(read) == "Hello", "fork data")
	if _, err = syscall.Wait4(int(pid), &status, syscall.WNOHANG, nil); err != syscall.ECHILD {
		panic("double wait")
	}
}

func execChild() {
	require(os.Getppid() > 0 && os.Getenv("PARENT") == strconv.Itoa(os.Getppid()), "getppid")
	require(len(os.Args) == 3 && os.Args[2] == "two words", "argv")
	require(os.Getenv("PATH") == "", "envp")
	dir, err := os.Getwd()
	check(err)
	require(dir == "/tmp", "exec cwd")
	_, err = io.Copy(os.Stdout, os.Stdin)
	check(err)
	fmt.Fprint(os.Stderr, "stderr")
	os.Exit(7)
}

func commands() {
	data := bytes.Repeat([]byte("echo"), 12000)
	run := func(bin string) {
		cmd := exec.Command(bin, "child", "two words")
		cmd.Stdin = bytes.NewReader(data)
		cmd.Dir = "/tmp"
		cmd.Env = []string{"PARENT=" + strconv.Itoa(os.Getpid()), "GOMAXPROCS=2"}
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 7 || !bytes.Equal(out, append(data, "stderr"...)) {
			panic(fmt.Sprintf("exec %s: %v (%d bytes) %.300s", bin, err, len(out), out))
		}
	}
	run("app")
	if err := exec.Command("/tmp/missing").Run(); !errors.Is(err, syscall.ENOENT) {
		panic(fmt.Sprintf("exec missing: %v", err))
	}
	check(os.WriteFile("/tmp/tool", make([]byte, 100), 0600))
	err := exec.Command("/tmp/tool").Run()
	require(errors.Is(err, syscall.EACCES), "nonexecutable")
	check(os.Chmod("/tmp/tool", 0755))
	err = exec.Command("/tmp/tool").Run()
	require(errors.Is(err, syscall.ENOEXEC), "bad ELF")
	bin, err := os.ReadFile("/proc/self/exe")
	check(err)
	check(os.WriteFile("/tmp/tool", bin, 0755))
	run("/tmp/tool")
	check(os.Remove("/tmp/tool"))
	fmt.Println("exec ok")
}

func awaitSignal(ch <-chan os.Signal, want syscall.Signal) {
	select {
	case sig := <-ch:
		require(sig == want, "unexpected signal")
	case <-time.After(3 * time.Second):
		panic(fmt.Sprintf("timeout waiting for signal %v", want))
	}
}

func mask(how uintptr, set, old *uint64) syscall.Errno {
	_, _, e := syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, how, uintptr(unsafe.Pointer(set)), uintptr(unsafe.Pointer(old)), 8, 0, 0)
	return e
}

//go:noinline
func recoverFault(p *int) (ok bool) {
	defer func() { ok = recover() != nil }()
	*p = 123
	return false
}

func signalChild() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	fmt.Print("ready")
	awaitSignal(ch, syscall.SIGTERM)
	os.Exit(19)
}

func signalWaits(ch <-chan os.Signal) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var prev, after, empty uint64
	const sig = syscall.SIGUSR1
	set := uint64(1 << (sig - 1))
	require(mask(0, &set, &prev) == 0, "sigwait block")
	send := func() { check(syscall.Tgkill(os.Getpid(), syscall.Gettid(), sig)) }
	send()
	var info [16]uint64
	var zero syscall.Timespec
	wait := func() (uintptr, syscall.Errno) {
		got, _, e := syscall.RawSyscall6(syscall.SYS_RT_SIGTIMEDWAIT, uintptr(unsafe.Pointer(&set)), uintptr(unsafe.Pointer(&info[0])), uintptr(unsafe.Pointer(&zero)), 8, 0, 0)
		return got, e
	}
	got, e := wait()
	require(e == 0 && got == uintptr(sig) && info[0] == uint64(sig) && int32(info[1]) == -6 && int(info[2]) == os.Getpid(), "sigwait info")
	_, e = wait()
	require(e == syscall.EAGAIN, "sigwait timeout")
	send()
	_, _, e = syscall.RawSyscall(syscall.SYS_RT_SIGSUSPEND, uintptr(unsafe.Pointer(&empty)), 8, 0)
	require(e == syscall.EINTR, "sigsuspend")
	require(mask(2, nil, &after) == 0 && after == prev|set, "sigsuspend mask")
	awaitSignal(ch, sig)
	send()
	ts := syscall.Timespec{Sec: 1}
	_, _, e = syscall.Syscall6(syscall.SYS_PPOLL, 0, 0, uintptr(unsafe.Pointer(&ts)), uintptr(unsafe.Pointer(&empty)), 8, 0)
	require(e == syscall.EINTR, "poll ignored a pending signal")
	require(mask(2, &prev, &after) == 0 && after == prev|set, "poll mask")
	awaitSignal(ch, sig)
}

func signals() {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGUSR1, syscall.SIGUSR2, syscall.SIGPIPE)
	defer signal.Stop(ch)
	signalWaits(ch)
	check(syscall.Kill(os.Getpid(), 0))
	check(syscall.Kill(os.Getpid(), syscall.SIGUSR1))
	awaitSignal(ch, syscall.SIGUSR1)

	runtime.LockOSThread()
	var ss [3]uint64
	_, _, errno := syscall.RawSyscall(syscall.SYS_SIGALTSTACK, 0, uintptr(unsafe.Pointer(&ss[0])), 0)
	require(errno == 0 && ss[0] != 0 && ss[1] == 0 && ss[2] >= 5120, "sigaltstack")
	var prev, pending uint64
	set := uint64(1<<(syscall.SIGUSR2-1) | 1<<(syscall.SIGKILL-1) | 1<<(syscall.SIGSTOP-1))
	require(mask(0, &set, &prev) == 0, "block signal")
	check(syscall.Tgkill(os.Getpid(), syscall.Gettid(), syscall.SIGUSR2))
	_, _, errno = syscall.RawSyscall(syscall.SYS_RT_SIGPENDING, uintptr(unsafe.Pointer(&pending)), 8, 0)
	require(errno == 0 && pending&(1<<(syscall.SIGUSR2-1)) != 0, "pending signal")
	var effective uint64
	require(mask(2, &prev, &effective) == 0 && effective&set == 1<<(syscall.SIGUSR2-1), "unblock signal")
	runtime.UnlockOSThread()
	awaitSignal(ch, syscall.SIGUSR2)
	signal.Ignore(syscall.SIGUSR2)
	check(syscall.Kill(os.Getpid(), syscall.SIGUSR2))
	require(signal.Ignored(syscall.SIGUSR2), "signal ignore")
	r, w, err := os.Pipe()
	check(err)
	check(r.Close())
	_, err = w.Write([]byte{1})
	require(errors.Is(err, syscall.EPIPE), "EPIPE")
	check(w.Close())
	awaitSignal(ch, syscall.SIGPIPE)

	require(recoverFault(nil), "recover from SIGSEGV")
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		cmd := exec.Command(os.Args[0], "signal")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := cmd.StdoutPipe()
		check(err)
		cmd.Stderr = os.Stderr
		check(cmd.Start())
		var buf [5]byte
		_, err = io.ReadFull(out, buf[:])
		check(err)
		require(string(buf[:]) == "ready", "signal child")
		pid := cmd.Process.Pid
		pgid, err := syscall.Getpgid(pid)
		check(err)
		require(pgid == pid, "child process group")
		check(syscall.Kill(-pgid, syscall.SIGSTOP))
		var event syscall.WaitStatus
		n, err := syscall.Wait4(pid, &event, syscall.WUNTRACED, nil)
		check(err)
		require(n == pid && event.Stopped() && event.StopSignal() == syscall.SIGSTOP, "wait for SIGSTOP")
		check(cmd.Process.Signal(syscall.SIGCONT))
		n, err = syscall.Wait4(-pgid, &event, syscall.WCONTINUED, nil)
		check(err)
		require(n == pid && event.Continued(), "wait for SIGCONT")
		check(cmd.Process.Signal(sig))
		err = cmd.Wait()
		var exit *exec.ExitError
		require(errors.As(err, &exit), "signal child exited successfully")
		status := exit.Sys().(syscall.WaitStatus)
		if sig == syscall.SIGTERM {
			require(status.Exited() && status.ExitStatus() == 19, "child signal handler")
		} else {
			require(status.Signaled() && status.Signal() == syscall.SIGKILL, "child SIGKILL status")
		}
	}
	fmt.Println("signals ok")
}

// With one P, a goroutine in a tight loop can only be interrupted by
// the runtime's SIGURG preemption path. There is no call in the loop.
func preempt() {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)
	var stop atomic.Bool
	go func() {
		time.Sleep(10 * time.Millisecond)
		stop.Store(true)
	}()
	for !stop.Load() {
	}
	fmt.Println("preemption ok")
}

func linuxABI() {
	require(runtime.GOOS == "linux" && os.Getpagesize() == 4096, "Linux page size")
	var name syscall.Utsname
	check(syscall.Uname(&name))
	require(name.Sysname[0] == 'C' && name.Machine[0] != 0, "uname")
	var sys syscall.Sysinfo_t
	check(syscall.Sysinfo(&sys))
	require(sys.Totalram >= sys.Freeram && sys.Freeram != 0 && sys.Procs > 0 && sys.Unit == 1, "sysinfo")
	var cpus uint64
	n, _, code := syscall.Syscall(syscall.SYS_SCHED_GETAFFINITY, 0, 8, uintptr(unsafe.Pointer(&cpus)))
	require(code == 0 && n == 8 && cpus == 1<<runtime.NumCPU()-1, "sched_getaffinity")
	_, _, code = syscall.Syscall(syscall.SYS_SCHED_GETAFFINITY, 0, 8, 1)
	require(code == syscall.EFAULT, "sched_getaffinity bad address")
	var lim syscall.Rlimit
	check(syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim))
	require(lim.Cur == lim.Max && lim.Cur >= 128, "open file limit")
	var usage syscall.Rusage
	check(syscall.Getrusage(syscall.RUSAGE_SELF, &usage))
	var tv syscall.Timeval
	check(syscall.Gettimeofday(&tv))
	require(time.Since(time.Unix(tv.Sec, tv.Usec*1000)).Abs() < time.Second, "gettimeofday")
	data, err := syscall.Mmap(-1, 0, 8192, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	check(err)
	data[4096] = 1
	var vec [2]byte
	_, _, errno := syscall.Syscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&vec[0])))
	require(errno == 0 && vec[1] == 1, "mincore")
	check(syscall.Munmap(data))
	rand.Read(vec[:])
	aux, err := os.ReadFile("/proc/self/auxv")
	check(err)
	var page, entry, random, vdso, phdr, phent, phnum, execname bool
	for len(aux) >= 16 {
		key, val := binary.LittleEndian.Uint64(aux), binary.LittleEndian.Uint64(aux[8:])
		switch key {
		case 3:
			phdr = val != 0
		case 4:
			phent = val == 56
		case 5:
			phnum = val > 0
		case 6:
			page = val == 4096
		case 9:
			entry = val != 0
		case 25:
			random = val != 0
		case 31:
			execname = val != 0
		case 33:
			vdso = val != 0
		}
		aux = aux[16:]
	}
	require(page && entry && random && vdso && phdr && phent && phnum && execname, "auxv")
	_, _, errno = syscall.RawSyscall6(syscall.SYS_RT_SIGPROCMASK, 0, 0, 0, 16, 0, 0)
	require(errno == syscall.EINVAL, "invalid sigset size")
	_, _, errno = syscall.RawSyscall6(syscall.SYS_RT_SIGACTION, uintptr(syscall.SIGUSR1), 0, 1, 8, 0, 0)
	require(errno == syscall.EFAULT, "invalid sigaction pointer")
	fmt.Println("abi ok")
}

//go:noinline
func sampleCPU() {
	end := time.Now().Add(150 * time.Millisecond)
	for time.Now().Before(end) {
	}
}

func profile() {
	var out bytes.Buffer
	check(pprof.StartCPUProfile(&out))
	sampleCPU()
	pprof.StopCPUProfile()
	r, err := gzip.NewReader(&out)
	check(err)
	decoded, err := io.ReadAll(r)
	check(err)
	check(r.Close())
	require(bytes.Contains(decoded, []byte("main.sampleCPU")), "CPU profile has no samples of the busy function")
	fmt.Println("profile ok")
}

// The host harness launches these two instances together. They have
// distinct PID namespaces for signal delivery and distinct loopback sockets.
func isolation(hold bool) {
	const address = "127.0.0.1:34321"
	const abstract = "@capybara-scope"
	if !hold {
		conn, err := net.DialTimeout("tcp4", address, time.Second)
		require(conn == nil && errors.Is(err, syscall.ECONNREFUSED), "found another app's listener")
		require(syscall.Kill(-1, 0) == syscall.ESRCH, "found another app's processes")
		conn, err = net.DialTimeout("unix", abstract, time.Second)
		require(conn == nil && errors.Is(err, syscall.ECONNREFUSED), "found another app's abstract socket")
	}
	unix, err := net.Listen("unix", abstract)
	check(err)
	defer unix.Close()
	ln, err := net.Listen("tcp4", address)
	check(err)
	defer ln.Close()
	if hold {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt)
		fmt.Println("waiting for interrupt")
		select {
		case <-ch:
			fmt.Println("interrupted")
		case <-time.After(30 * time.Second):
			panic("no Ctrl-C")
		}
	}
}

// Contact a server on the test host via QEMU's emulated network, with
// an explicitly wildcard-bound source socket and Go's default CA search.
func wire() {
	pool, err := x509.SystemCertPool()
	check(err)
	require(len(pool.Subjects()) != 0, "no public root certificates")
	fmt.Println("send test URL")
	var url string
	_, err = fmt.Fscanln(os.Stdin, &url)
	check(err)
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{}}
	tr := &http.Transport{DialContext: dialer.DialContext}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 15 * time.Second}
	data := bytes.Repeat([]byte("GO over the virtual NIC\x00"), 10000)
	res, err := client.Post(url, "application/octet-stream", bytes.NewReader(data))
	check(err)
	out, err := io.ReadAll(res.Body)
	check(err)
	check(res.Body.Close())
	require(res.StatusCode == 200 && bytes.Equal(out, data), "wire payload")
	ln, err := net.Listen("tcp", ":8182")
	check(err)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := io.ReadAll(r.Body)
		check(err)
		_, err = w.Write(request)
		check(err)
	})}
	go server.Serve(ln)
	fmt.Println("accepting requests")
	var command string
	_, err = fmt.Fscanln(os.Stdin, &command)
	check(err)
	require(command == "done", "missing reply")
	check(server.Close())
	fmt.Println("wire ok")
}

func terminal() {
	fd, err := syscall.Open("/dev/tty", syscall.O_RDWR, 0)
	check(err)
	defer syscall.Close(fd)
	ioctl := func(op uintptr, addr unsafe.Pointer) {
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(addr))
		if errno != 0 {
			panic(errno)
		}
	}
	var group int32
	ioctl(syscall.TIOCGPGRP, unsafe.Pointer(&group))
	require(int(group) == syscall.Getpgrp(), "foreground group")
	ioctl(syscall.TIOCSPGRP, unsafe.Pointer(&group))
	var window [4]uint16
	ioctl(syscall.TIOCGWINSZ, unsafe.Pointer(&window))
	require(window[0] == 24 && window[1] == 80, "initial terminal size")
	changed := make(chan os.Signal, 1)
	signal.Notify(changed, syscall.SIGWINCH)
	defer signal.Stop(changed)
	window[1] = 100
	ioctl(syscall.TIOCSWINSZ, unsafe.Pointer(&window))
	select {
	case <-changed:
	case <-time.After(3 * time.Second):
		panic("no SIGWINCH")
	}
	var mode syscall.Termios
	ioctl(syscall.TCGETS, unsafe.Pointer(&mode))
	require(mode.Lflag&syscall.ICANON != 0, "initial terminal mode")
	var b [8]byte
	check(syscall.SetNonblock(fd, true))
	_, err = syscall.Read(fd, b[:])
	require(err == syscall.EAGAIN, "nonblocking console")
	check(syscall.SetNonblock(fd, false))
	fmt.Println("enter line")
	v := [2]syscall.Iovec{{Base: &b[0], Len: 2}, {Base: &b[2], Len: 6}}
	n, _, errno := syscall.Syscall(syscall.SYS_READV, 0, uintptr(unsafe.Pointer(&v)), 2)
	require(errno == 0 && n == 4 && string(b[:4]) == "abc\n", "canonical readv")
	size, err := syscall.Read(fd, b[:])
	check(err)
	require(size == 0, "terminal EOF")
	raw := mode
	raw.Lflag &^= syscall.ECHO | syscall.ICANON | syscall.ISIG
	raw.Iflag &^= syscall.ICRNL
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 0, 1
	ioctl(syscall.TCSETS, unsafe.Pointer(&raw))
	start := time.Now()
	size, err = syscall.Read(0, b[:])
	check(err)
	require(size == 0 && time.Since(start) >= 90*time.Millisecond, "terminal timeout")
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 2, 0
	ioctl(syscall.TCSETS, unsafe.Pointer(&raw))
	fmt.Println("raw mode")
	size, err = syscall.Read(0, b[:])
	check(err)
	require(size == 2 && b[0] == 3 && b[1] == '\r', "raw input")
	ioctl(syscall.TCSETS, unsafe.Pointer(&mode))
	fmt.Println("terminal ok")
}

// Writers share a mount buffer. Exercise independent offsets on both
// sides of a cache boundary, then shrink a file with an outstanding write.
func overwritePeers() {
	const page, workers, pages = 4096, 4, 33
	const start = 2<<20 - 64*page
	const end = start + workers*pages*page
	f, err := os.Create("peers")
	check(err)
	check(f.Truncate(end))
	done := make(chan bool, workers)
	for worker := range workers {
		go func() {
			// Use an unaligned source and reuse it immediately on return.
			buf := make([]byte, page+1)[1:]
			for i := worker * pages; i < (worker+1)*pages; i++ {
				for j := range buf {
					buf[j] = byte(i + 1)
				}
				n, err := f.WriteAt(buf, start+int64(i*page))
				check(err)
				require(n == page, "short peer overwrite")
				clear(buf)
			}
			done <- true
		}()
	}
	for range workers {
		<-done
	}
	buf := make([]byte, page)
	for i := range workers * pages {
		_, err := f.ReadAt(buf, start+int64(i*page))
		check(err)
		require(bytes.Equal(buf, bytes.Repeat([]byte{byte(i + 1)}, page)), "mixed peer writes")
	}
	buf[0] ^= 1
	_, err = f.WriteAt(buf, end-page)
	check(err)
	check(f.Truncate(end - page))
	check(f.Truncate(end))
	_, err = f.ReadAt(buf, end-page)
	check(err)
	require(bytes.Equal(buf, make([]byte, page)), "write survived truncation")
	check(f.Close())
	check(os.Remove("peers"))
}

// Each invocation has a fresh mount. Use the same file and length on
// both sides of a volume replacement, including an unaligned tail.
func readCache(mode string) {
	const at, size = 512 << 10, 256 << 10
	data := make([]byte, (2<<20)+37)
	for i := range data {
		data[i] = byte(i*37 + i/251)
	}
	patch := data[at : at+size]
	switch mode {
	case "seed":
		check(os.WriteFile("payload", data, 0600))
	case "change", "changed":
		for i := range patch {
			patch[i] ^= 0x55
		}
		if mode == "change" {
			f, err := os.OpenFile("payload", os.O_RDWR, 0)
			check(err)
			n, err := f.WriteAt(patch, at)
			check(err)
			require(n == size, "short cached overwrite")
			check(f.Sync())
			check(f.Close())
		}
	case "original":
	default:
		panic("unknown cache test")
	}
	// A cache hit requires a resident, writable destination. Fault it
	// in before the read so the fallback cannot mask a stale entry.
	got := bytes.Repeat([]byte{0x64}, len(data))
	f, err := os.Open("payload")
	check(err)
	n, err := f.ReadAt(got[at:at+size], at)
	check(err)
	require(n == size && bytes.Equal(got[at:at+size], patch), "stale cache after volume replacement")
	_, err = io.ReadFull(f, got)
	check(err)
	check(f.Close())
	require(bytes.Equal(got, data), "wrong data after reopening a private volume")
	fmt.Println("cache ok")
}

// The same open description can mix ordinary and synchronized writes.
// Verify the bytes again offline after exit or an abrupt stop.
func syncFlags(f *os.File) {
	const page = 4096
	fd := int(f.Fd())
	for i, flag := range []int{unix.RWF_DSYNC, unix.RWF_SYNC} {
		data := bytes.Repeat([]byte{byte(i + 11)}, page)
		n, err := unix.Pwritev2(fd, [][]byte{data[:17], nil, data[17:]}, int64((10+i)*page), flag)
		check(err)
		require(n == page, "short synchronized vector")
	}
	const syncMask = unix.O_SYNC | unix.O_DSYNC
	_, err := unix.FcntlInt(f.Fd(), unix.F_SETFL, syncMask)
	check(err)
	flags, err := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	check(err)
	require(flags&syncMask == 0, "changed sync flags on ordinary descriptor")
	for i, flag := range []int{unix.O_DSYNC, unix.O_SYNC} {
		s, err := unix.Open("record", unix.O_RDWR|flag, 0)
		check(err)
		_, err = unix.FcntlInt(uintptr(s), unix.F_SETFL, unix.O_APPEND)
		check(err)
		flags, err := unix.FcntlInt(uintptr(s), unix.F_GETFL, 0)
		check(err)
		require(flags&syncMask == flag && flags&unix.O_APPEND != 0, "lost open flags")
		data := bytes.Repeat([]byte{byte(i + 13)}, page)
		n, err := unix.Pwritev2(s, [][]byte{data}, int64((12+i)*page), unix.RWF_NOAPPEND)
		check(err)
		require(n == page, "short synchronized write")
		check(unix.Close(s))
	}
}

// Interleave short headers and bodies from independent open descriptions.
// File positions and O_APPEND must include prior buffered growth.
func journalWrites() {
	a, err := unix.Open("journal", unix.O_CREAT|unix.O_RDWR|unix.O_APPEND, 0600)
	check(err)
	b, err := unix.Open("journal", unix.O_RDWR, 0)
	check(err)
	side, err := os.Create("side")
	check(err)
	const header, records = 7, 150
	var want []byte
	body := bytes.Repeat([]byte{7}, 4096)
	for i := range records {
		head := []byte{byte(i), 1, 2, 3, 4, 5, 6}
		n, err := unix.Write(a, head)
		check(err)
		require(n == len(head), "short append")
		want = append(want, head...)
		n, err = unix.Pwritev2(b, [][]byte{body[:19], nil, body[19:]}, 0, unix.RWF_APPEND)
		check(err)
		require(n == len(body), "short appended vector")
		want = append(want, body...)
		_, err = side.Write(head)
		check(err)
		if i%17 == 0 {
			check(unix.Fdatasync(b))
		}
	}
	pos, err := unix.Seek(a, 0, io.SeekCurrent)
	check(err)
	require(pos == int64(len(want)-len(body)), "wrong append position")
	pos, err = unix.Seek(b, 0, io.SeekCurrent)
	check(err)
	require(pos == 0, "positioned append moved cursor")
	check(unix.Close(a))
	check(unix.Close(b))
	check(side.Close())
	got, err := os.ReadFile("journal")
	check(err)
	require(bytes.Equal(got, want), "mixed journal writes")
	got, err = os.ReadFile("side")
	check(err)
	require(len(got) == records*header, "lost interleaved writes")
	for i := range records {
		at := i * (header + len(body))
		require(bytes.Equal(got[i*header:(i+1)*header], want[at:at+header]), "bad header")
	}
	check(os.Remove("journal"))
	check(os.Remove("side"))
}

// Keep both descriptors open. Syncing another file must not make the
// unsynced length of an append durable ahead of its bytes.
func pendingAppend() {
	log, err := os.OpenFile("record", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	check(err)
	other, err := os.Create("other")
	check(err)
	// Cross a 1 MiB chunk boundary starting inside a sector.
	_, err = log.Write(bytes.Repeat([]byte{'a'}, (1<<20)-17))
	check(err)
	check(log.Sync())
	check(other.Sync())
	_, err = log.Write(bytes.Repeat([]byte{'b'}, 507))
	check(err)
	_, err = other.WriteString("durable")
	check(err)
	check(other.Sync())
	fmt.Println("other file synced")
	time.Sleep(time.Minute)
	runtime.KeepAlive(log)
	runtime.KeepAlive(other)
}

// Write a durable prefix, then leave the last write to close, exit or
// the timer. The power-loss case changes whole pages until QEMU stops.
func writeback(mode string) {
	if mode == "append" {
		pendingAppend()
		return
	}
	const page = 4096
	f, err := os.Create("record")
	check(err)
	// Cross a full writeback window and leave a short tail.
	buf := make([]byte, 2<<20+256<<10)
	_, err = f.Write(buf)
	check(err)
	check(f.Sync())
	other, err := os.OpenFile("record", os.O_RDWR, 0)
	check(err)
	put := func(i int) {
		part := buf[i*page : (i+1)*page]
		for j := range part {
			part[j] = byte(i + 1)
		}
		n, err := f.WriteAt(part, int64(i*page))
		check(err)
		require(n == page, "short overwrite")
	}
	if mode == "sparse" {
		// Both failed writes must return a borrowed frame even when
		// no bytes were accepted. The host checks free memory at exit.
		for _, op := range []uintptr{syscall.SYS_PWRITE64, syscall.SYS_PWRITEV} {
			_, _, errno := syscall.Syscall6(op, f.Fd(), 1, 1, 0, 0, 0)
			require(errno == syscall.EFAULT, "bad write address")
		}
		mode = "exit"
	}
	if mode == "exit" {
		overwritePeers()
		journalWrites()
	}
	put(0)
	put(1)
	check(syscall.Fdatasync(int(f.Fd())))
	put(2)
	check(f.Sync())
	put(3)
	tmp := make([]byte, 4*page)
	_, err = other.ReadAt(tmp, 0)
	check(err)
	require(bytes.Equal(buf[:len(tmp)], tmp), "stale second descriptor")
	put(4)
	view, err := syscall.Mmap(int(other.Fd()), 4*page, page, syscall.PROT_READ, syscall.MAP_PRIVATE)
	check(err)
	require(bytes.Equal(buf[4*page:5*page], view), "stale file mapping")
	check(syscall.Munmap(view))
	put(5)
	check(other.Close())
	_, err = f.Seek(6*page, 0)
	check(err)
	for i := 6; i < 8; i++ {
		n, err := f.Write(bytes.Repeat([]byte{byte(i + 1)}, page))
		check(err)
		require(n == page, "short sequential overwrite")
	}
	syscall.Sync()
	put(8)
	syncfs := uintptr(267)
	if runtime.GOARCH == "amd64" {
		syncfs = 306
	}
	_, _, errno := syscall.Syscall(syncfs, f.Fd(), 0, 0)
	require(errno == 0, "syncfs")
	syncFlags(f)
	put(9)
	switch mode {
	case "exit":
		return // leave f open
	case "idle":
		time.Sleep(50 * time.Millisecond)
		fmt.Println("timer elapsed")
		time.Sleep(time.Minute)
	case "busy":
		const n = 16 << 10
		for generation := 1; ; generation++ {
			chunk := buf[:n]
			for j := range chunk {
				chunk[j] = byte(generation%251 + 1)
			}
			for at := 256 << 10; at < len(buf); at += n {
				_, err = f.WriteAt(chunk, int64(at))
				check(err)
			}
			if generation == 1 {
				// Require one complete generation even if QEMU stops
				// before the last unsynced tail reaches the device.
				check(f.Sync())
				fmt.Println("writing pages")
			}
		}
	default:
		panic("unknown writeback test")
	}
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "readcache" {
		readCache(os.Args[2])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "writeback" {
		writeback(os.Args[2])
		return
	}
	switch os.Args[0] {
	case "/bin/terminal":
		terminal()
		return
	case "/bin/wire":
		wire()
		return
	case "/bin/status":
		code, err := strconv.Atoi(os.Args[1])
		check(err)
		os.Exit(code)
	case "/bin/hold":
		if len(os.Args) == 2 {
			require(os.Getenv("TERM") == os.Args[1], "console terminal type")
			if os.Args[1] == "capybara" {
				entry, err := os.ReadFile(os.Getenv("TERMINFO") + "/c/capybara")
				check(err)
				require(bytes.Contains(entry, []byte("\x1b[?1049h")) && bytes.Contains(entry, []byte("\x1b[?25l")), "console terminfo")
			}
		}
		isolation(true)
		return
	case "/bin/isolate":
		require(len(os.Args) == 3 && os.Args[1] == "--port=123" && os.Args[2] == "hello", "launch arguments")
		require(os.Getenv("HOME") == "/tmp" && os.Getenv("HELLO") == "a=b", "launch environment")
		value, found := os.LookupEnv("EMPTY")
		require(found && value == "", "empty variable")
		isolation(false)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		serveChild()
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "dial" {
		conn, err := net.Dial("unix", os.Args[2])
		check(err)
		var b [4]byte
		_, err = io.ReadFull(conn, b[:])
		check(err)
		require(string(b[:]) == "ping", "Unix child request")
		_, err = conn.Write([]byte("pong"))
		check(err)
		check(conn.Close())
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "signal" {
		signalChild()
	}
	if len(os.Args) > 1 && os.Args[1] == "child" {
		execChild()
	}
	linuxABI()
	files()
	links()
	mappings()
	fileLocks()
	fork()
	eventSets()
	pipes()
	commands()
	signals()
	preempt()
	profile()
	unixSockets()
	sockets()
	https()
	fmt.Println("native ok")
}
