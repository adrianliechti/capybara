package sshd

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/adrianliechti/capybara/internal/guest"
)

// Volumes are separate from SFTP. Opening an import reserves a private,
// zero-filled disk. Closing without publishing discards it. A snapshot
// remains private throughout an export and disappears on close.
type Volumes struct {
	Stage   func(name string, image bool, size int64) (*os.File, error)
	Publish func(*os.File) error
	Open    func(name string, snapshot bool) (*os.File, error)
}

const copyUsage = "use SSH without a terminal for volume export NAME [--clone] [--gzip], volume import NAME BYTES [--gzip] or image import NAME BYTES [--gzip]. Omit BYTES for a Capybara gzip backup"
const sizeComment = "Capybara volume of %d bytes"

// Transfer runs one of the commands of stream for the web console.
func (v *Volumes) Transfer(ctx context.Context, line string, in io.Reader, out io.Writer) error {
	ok, err := v.stream(ctx, line, false, in, out)
	if !ok && err == nil {
		return errors.New(copyUsage)
	}
	return err
}

// stream only handles binary, non-PTY exec requests. No banner, prompt,
// progress message or diagnostic may become part of the output.
func (v *Volumes) stream(ctx context.Context, line string, tty bool, in io.Reader, out io.Writer) (bool, error) {
	args := strings.Fields(line)
	if len(args) < 2 || !(args[0] == "volume" && (args[1] == "import" || args[1] == "export") || args[0] == "image" && args[1] == "import") {
		return false, nil
	}
	usage := errors.New(copyUsage)
	if tty || len(args) < 3 || !guest.VolumeName([]byte(args[2])) {
		return true, usage
	}
	name, export, image := args[2], args[1] == "export", args[0] == "image"
	var clone, packed bool
	var size int64
	for _, opt := range args[3:] {
		switch {
		case opt == "--clone" && export && !clone:
			clone = true
		case opt == "--gzip" && !packed:
			packed = true
		case !export && size == 0:
			n, err := strconv.ParseInt(opt, 10, 64)
			if err != nil || n <= 0 {
				return true, usage
			}
			size = n
		default:
			return true, usage
		}
	}
	if export {
		f, err := v.Open(name, clone)
		if errors.Is(err, syscall.EBUSY) {
			return true, fmt.Errorf("volume %s is in use, add --clone to export a snapshot", name)
		}
		if err != nil {
			return true, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return true, err
		}
		return true, exportDisk(ctx, out, f, info.Size(), packed)
	}
	if packed {
		z, err := gzip.NewReader(in)
		if err != nil {
			return true, err
		}
		defer z.Close()
		in = z
		if size == 0 {
			if _, err := fmt.Sscanf(z.Comment, sizeComment, &size); err != nil || fmt.Sprintf(sizeComment, size) != z.Comment {
				return true, errors.New("specify the uncompressed size in bytes")
			}
		}
	}
	if size <= 0 || size > 512<<30 || image && size > 288<<20 {
		return true, usage
	}
	f, err := v.Stage(name, image, size)
	if err != nil {
		return true, err
	}
	defer f.Close()
	if err := importDisk(ctx, f, in, size); err != nil {
		return true, fmt.Errorf("discarded incomplete import: %w", err)
	}
	return true, v.Publish(f)
}

var zeros [256 << 10]byte

func importDisk(ctx context.Context, dst io.WriterAt, in io.Reader, size int64) error {
	buf := make([]byte, len(zeros))
	for at := int64(0); at < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(in, buf[:min(size-at, int64(len(buf)))])
		if err != nil {
			return err
		}
		// Empty blocks need no allocation. A short final sector is padded.
		if !bytes.Equal(buf[:n], zeros[:n]) {
			block := buf[:(n+511)&^511]
			clear(block[n:])
			written, err := dst.WriteAt(block, at)
			if err != nil {
				return err
			}
			if written != len(block) {
				return io.ErrShortWrite
			}
		}
		at += int64(n)
	}
	// This also forces gzip to verify the checksum of the last member.
	if n, err := in.Read(buf[:1]); n != 0 || err != io.EOF {
		if n == 0 && err != nil {
			return err
		}
		return errors.New("more data than the specified size")
	}
	return ctx.Err()
}

// Each full zero block can reuse the same compressed gzip member. Sparse
// guest disks often contain several GiB of zeros.
func exportDisk(ctx context.Context, w io.Writer, src io.ReaderAt, size int64, packed bool) error {
	out := bufio.NewWriterSize(w, 64<<10)
	var hole bytes.Buffer
	var z *gzip.Writer
	open := false
	if packed {
		z, _ = gzip.NewWriterLevel(&hole, gzip.BestSpeed)
		z.Write(zeros[:])
		z.Close()
		z.Reset(out)
		z.Comment = fmt.Sprintf(sizeComment, size)
		open = true
	}
	b := make([]byte, len(zeros))
	for at := int64(0); at < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(size-at, int64(len(b)))
		got, err := src.ReadAt(b[:(n+511)&^511], at)
		if err != nil && err != io.EOF {
			return err
		}
		if int64(got) < n {
			return io.ErrUnexpectedEOF
		}
		switch {
		case !packed:
			_, err = out.Write(b[:n])
		case n == int64(len(b)) && bytes.Equal(b, zeros[:]):
			if open {
				if err = z.Close(); err != nil {
					return err
				}
				open = false
			}
			_, err = out.Write(hole.Bytes())
		default:
			if !open {
				z.Reset(out)
				open = true
			}
			_, err = z.Write(b[:n])
		}
		if err != nil {
			return err
		}
		at += n
	}
	if open {
		if err := z.Close(); err != nil {
			return err
		}
	}
	return out.Flush()
}
