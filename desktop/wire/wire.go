// Package wire is the wire format of Wayland: messages of 32-bit words over a
// Unix socket, with file descriptors beside them. The compositor and the
// windows use the same code. See https://wayland.freedesktop.org/docs/html.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"

	"golang.org/x/sys/unix"
)

const (
	headerSize = 8
	maxMessage = 1<<16 - 4 // the size is a 16-bit number
	maxFDs     = 28        // of one write, as in libwayland
	maxQueue   = 4 << 20   // bytes that the other side has not read
)

// ErrTruncated is a message whose arguments do not fit its size.
var ErrTruncated = errors.New("wayland: truncated message")

// Message is one received request or event. Its arguments are read in order.
// After a malformed one, all others are zero and Err tells.
type Message struct {
	Object uint32
	Op     uint16
	data   []byte
	conn   *Conn
	err    error
}

// Err tells whether an argument was missing.
func (m *Message) Err() error { return m.err }

// Uint reads a number, or the name of an object.
func (m *Message) Uint() uint32 {
	if len(m.data) < 4 {
		m.err, m.data = ErrTruncated, nil
		return 0
	}
	v := binary.NativeEndian.Uint32(m.data)
	m.data = m.data[4:]
	return v
}

func (m *Message) Int() int32 { return int32(m.Uint()) }

// Fixed reads a number with 8 bits after the point.
func (m *Message) Fixed() float64 { return float64(m.Int()) / 256 }

// Array reads bytes, which are only valid until the next message.
func (m *Message) Array() []byte {
	n := int(m.Uint())
	if n < 0 || n > len(m.data) {
		m.err, m.data = ErrTruncated, nil
		return nil
	}
	b := m.data[:n]
	m.data = m.data[min(len(m.data), (n+3)&^3):]
	return b
}

func (m *Message) String() string {
	b := m.Array()
	if len(b) == 0 {
		return "" // null
	}
	if b[len(b)-1] != 0 {
		m.err = ErrTruncated
		return ""
	}
	return string(b[:len(b)-1])
}

// FD takes the next file descriptor. The caller closes it.
func (m *Message) FD() int {
	c := m.conn
	if len(c.fds) == 0 {
		m.err = errors.New("wayland: missing file descriptor")
		return -1
	}
	fd := c.fds[0]
	c.fds = c.fds[1:]
	return fd
}

// Builder makes a message.
type Builder struct {
	b   []byte
	fds []int
}

// New starts a message to or from an object.
func New(object uint32, op uint16) *Builder {
	b := &Builder{b: make([]byte, 0, 32)}
	return b.Uint(object).Uint(uint32(op))
}

func (b *Builder) Uint(v uint32) *Builder {
	b.b = binary.NativeEndian.AppendUint32(b.b, v)
	return b
}

func (b *Builder) Int(v int) *Builder { return b.Uint(uint32(int32(v))) }

func (b *Builder) Fixed(v float64) *Builder { return b.Int(int(math.Round(v * 256))) }

func (b *Builder) Array(v []byte) *Builder {
	b.Uint(uint32(len(v)))
	b.b = append(b.b, v...)
	for len(b.b)&3 != 0 {
		b.b = append(b.b, 0)
	}
	return b
}

func (b *Builder) String(s string) *Builder { return b.Array(append([]byte(s), 0)) }

// FD sends a duplicate of the descriptor. The caller keeps its own.
func (b *Builder) FD(fd int) *Builder {
	b.fds = append(b.fds, fd)
	return b
}

// Conn is one end of a connection. One goroutine reads. Any may send: a writer
// of its own does the work, so that nobody waits for the other side.
type Conn struct {
	sock *net.UnixConn

	buf  []byte // received and not yet parsed
	used int    // the start of what was not handed out
	fds  []int

	mu     sync.Mutex
	wake   *sync.Cond
	queue  []byte
	out    []outFD
	closed bool
	done   chan struct{}
}

type outFD struct{ at, fd int } // at is the place in the queue

// NewConn takes over a socket.
func NewConn(sock *net.UnixConn) *Conn {
	c := &Conn{sock: sock, done: make(chan struct{})}
	c.wake = sync.NewCond(&c.mu)
	go c.write()
	return c
}

// Read waits for the next message.
func (c *Conn) Read() (*Message, error) {
	for {
		if b := c.buf[c.used:]; len(b) >= headerSize {
			size := int(binary.NativeEndian.Uint32(b[4:]) >> 16)
			if size < headerSize || size&3 != 0 {
				return nil, fmt.Errorf("wayland: message of %d bytes", size)
			}
			if len(b) >= size {
				c.used += size
				return &Message{
					Object: binary.NativeEndian.Uint32(b), Op: uint16(binary.NativeEndian.Uint32(b[4:])),
					data: b[headerSize:size], conn: c,
				}, nil
			}
		}
		if err := c.fill(); err != nil {
			return nil, err
		}
	}
}

// Buffered tells whether another message is here already.
func (c *Conn) Buffered() bool {
	b := c.buf[c.used:]
	return len(b) >= headerSize && len(b) >= int(binary.NativeEndian.Uint32(b[4:])>>16)
}

func (c *Conn) fill() error {
	const chunk = 64 << 10
	// A message still in use must not move, so there is a new buffer.
	rest := c.buf[c.used:]
	buf := make([]byte, len(rest), max(chunk, 2*len(rest)))
	copy(buf, rest)
	oob := make([]byte, unix.CmsgSpace(4*253))
	n, on, _, _, err := c.sock.ReadMsgUnix(buf[len(buf):cap(buf)], oob)
	if on > 0 {
		if list, e := unix.ParseSocketControlMessage(oob[:on]); e == nil {
			for i := range list {
				if fds, e := unix.ParseUnixRights(&list[i]); e == nil {
					for _, fd := range fds {
						unix.CloseOnExec(fd)
					}
					c.fds = append(c.fds, fds...)
				}
			}
		}
	}
	if err != nil {
		return err
	}
	if n == 0 {
		return io.EOF
	}
	if len(c.fds) > 1024 {
		return errors.New("wayland: too many file descriptors")
	}
	c.buf, c.used = buf[:len(buf)+n], 0
	return nil
}

// Send queues a message. An error of the connection shows at Read.
func (c *Conn) Send(b *Builder) {
	size := len(b.b)
	if size > maxMessage {
		return
	}
	op := binary.NativeEndian.Uint32(b.b[4:])
	binary.NativeEndian.PutUint32(b.b[4:], uint32(size)<<16|op&0xffff)
	var fds []int
	for _, fd := range b.fds {
		d, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			c.Close()
			return
		}
		fds = append(fds, d)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || len(c.queue)+size > maxQueue {
		for _, fd := range fds {
			unix.Close(fd)
		}
		if !c.closed { // it does not read
			c.shut()
		}
		return
	}
	for _, fd := range fds {
		c.out = append(c.out, outFD{len(c.queue), fd})
	}
	c.queue = append(c.queue, b.b...)
	c.wake.Signal()
}

func (c *Conn) write() {
	defer close(c.done)
	for {
		c.mu.Lock()
		for len(c.queue) == 0 && !c.closed {
			c.wake.Wait()
		}
		if len(c.queue) == 0 {
			c.mu.Unlock()
			c.sock.Close()
			return
		}
		data, fds := c.queue, c.out
		c.queue, c.out = nil, nil
		c.mu.Unlock()
		err := c.flush(data, fds)
		for _, f := range fds {
			unix.Close(f.fd)
		}
		if err != nil {
			c.mu.Lock()
			c.closed, c.queue = true, nil
			c.mu.Unlock()
		}
	}
}

func (c *Conn) flush(data []byte, fds []outFD) error {
	// Descriptors may arrive early but never late.
	for len(fds) > maxFDs {
		var list []int
		for _, f := range fds[:maxFDs] {
			list = append(list, f.fd)
		}
		end := fds[maxFDs-1].at + 4
		if err := c.send(data[:end], list); err != nil {
			return err
		}
		sent := end
		data, fds = data[end:], append([]outFD(nil), fds[maxFDs:]...)
		for i := range fds {
			fds[i].at = max(0, fds[i].at-sent)
		}
	}
	var list []int
	for _, f := range fds {
		list = append(list, f.fd)
	}
	return c.send(data, list)
}

func (c *Conn) send(data []byte, fds []int) error {
	var oob []byte
	if len(fds) > 0 {
		oob = unix.UnixRights(fds...)
	}
	for len(data) > 0 {
		n, _, err := c.sock.WriteMsgUnix(data, oob, nil)
		if err != nil {
			return err
		}
		data, oob = data[n:], nil
	}
	return nil
}

func (c *Conn) shut() {
	c.closed = true
	c.wake.Broadcast()
	c.sock.CloseRead()
}

// Close sends what is queued and ends the connection.
func (c *Conn) Close() {
	c.mu.Lock()
	if !c.closed {
		c.shut()
	}
	c.mu.Unlock()
}

// Drop closes descriptors that no message took. The reader calls it last.
func (c *Conn) Drop() {
	for _, fd := range c.fds {
		unix.Close(fd)
	}
	c.fds = nil
}

// Peer returns the process at the other end.
func (c *Conn) Peer() int {
	pid := 0
	if raw, err := c.sock.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) {
			if cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
				pid = int(cred.Pid)
			}
		})
	}
	return pid
}
