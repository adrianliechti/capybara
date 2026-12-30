package nfs

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"

	"github.com/adrianliechti/capybara/internal/files"
	"github.com/adrianliechti/capybara/internal/fs"
)

const (
	maxRecord      = 128 << 10
	maxIO          = 64 << 10
	maxConnections = 8
	maxFragments   = 64
	maxOperations  = 32
	leaseSeconds   = 60
	authSys        = 1
)

// Server implements a boot-local NFSv4.2 service. AUTH_SYS supplies no
// trusted identity. The kernel checks the peer on each file operation.
type Server struct {
	epoch uint64

	// Host I/O is serialized by the kernel. Keep the entire operation
	// and its replay record together even on a second TCP connection.
	mu        sync.Mutex
	clients   map[uint64]*client
	sessions  map[sessionID]*session
	opens     map[uint64]*openFile
	locks     fs.FileLocks
	exclusive [maxOpens]exclusive
	next      uint64
}

func New() *Server {
	var b [8]byte
	rand.Read(b[:])
	epoch := binary.BigEndian.Uint64(b[:])
	return &Server{
		epoch: epoch, next: epoch,
		clients: make(map[uint64]*client), sessions: make(map[sessionID]*session),
		opens: make(map[uint64]*openFile),
	}
}

// Serve owns ln until cancellation or a listener error.
func (s *Server) Serve(ctx context.Context, ln net.Listener, open func(syscall.RawConn) files.FS) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		ln.Close()
		wg.Wait()
	}()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	slots := make(chan struct{}, maxConnections)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		tcp, valid := c.(*net.TCPConn)
		if !valid {
			c.Close()
			continue
		}
		raw, err := tcp.SyscallConn()
		peer := tcp.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
		if err != nil || !peer.Is4() {
			c.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				defer c.Close()
				stop := context.AfterFunc(ctx, func() { c.Close() })
				defer stop()
				s.serveConn(c, peer, open(raw))
			}()
		default:
			c.Close()
		}
	}
}

// RFC 5531 section 11. Never allocate from an unchecked record marker.
// The fragment bound also limits streams of empty non-final fragments.
func readRecord(r io.Reader, buf []byte) ([]byte, error) {
	var marker [4]byte
	n := 0
	for range maxFragments {
		if _, err := io.ReadFull(r, marker[:]); err != nil {
			return nil, err
		}
		h := binary.BigEndian.Uint32(marker[:])
		size := int(h & 0x7fffffff)
		if size > len(buf)-n {
			break
		}
		if _, err := io.ReadFull(r, buf[n:n+size]); err != nil {
			return nil, err
		}
		n += size
		if h>>31 != 0 {
			return buf[:n], nil
		}
	}
	return nil, errors.New("NFS record exceeds limits")
}

func (s *Server) serveConn(c net.Conn, peer netip.Addr, store files.FS) {
	buf := make([]byte, maxRecord)
	for {
		c.SetReadDeadline(time.Now().Add(2 * leaseSeconds * time.Second))
		record, err := readRecord(c, buf)
		if err != nil {
			return
		}
		reply := s.rpc(record, peer, store)
		if len(reply) == 0 {
			return
		}
		c.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if n, err := c.Write(reply); err != nil || n != len(reply) {
			return
		}
	}
}

func (d *decoder) sysAuth() {
	d.uint() // stamp
	d.opaque(255)
	d.uint() // uid
	d.uint() // gid
	d.take(d.count(16) * 4)
}

// rpc returns a single marked reply. The session replay cache contains
// only the COMPOUND result, so a retransmission gets the caller's XID.
func (s *Server) rpc(record []byte, peer netip.Addr, store files.FS) []byte {
	d := decoder{b: record}
	xid, kind, vers := d.uint(), d.uint(), d.uint()
	if d.bad || kind != 0 {
		return nil
	}
	var out encoder
	out.uint(0)
	out.uint(xid)
	out.uint(1) // REPLY
	if vers != 2 {
		out.uint(1) // MSG_DENIED
		out.uint(0) // RPC_MISMATCH
		out.uint(2)
		out.uint(2)
	} else {
		program, version, proc := d.uint(), d.uint(), d.uint()
		flavor := d.uint()
		cred := decoder{b: d.opaque(400)}
		verifier := d.uint()
		ver := d.opaque(400)
		if flavor == authSys {
			cred.sysAuth()
		}
		if d.bad || !cred.done() || verifier != 0 || len(ver) != 0 || flavor != authSys && !(flavor == 0 && proc == 0) {
			out.uint(1) // MSG_DENIED
			out.uint(1) // AUTH_ERROR
			out.uint(1) // AUTH_BADCRED
		} else {
			out.uint(0) // MSG_ACCEPTED
			out.uint(0) // AUTH_NONE
			out.uint(0)
			switch {
			case program != 100003:
				out.uint(1)
			case version != 4:
				out.uint(2)
				out.uint(4)
				out.uint(4)
			case proc > 1:
				out.uint(3)
			case proc == 0:
				out.uint(0)
			default:
				out.uint(0)
				out = append(out, s.compound(d.b, len(record), peer, store)...)
			}
		}
	}
	out.set(0, 0x80000000|uint32(len(out)-4))
	return out
}
