package sshd

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestVolumeFormats(t *testing.T) {
	for _, n := range []int{1, 511, 512, len(zeros), len(zeros)*4 + 17} {
		data := make([]byte, n)
		if len(data) != len(zeros) {
			data[0], data[n-1] = 7, 13
		}
		for _, gzipOutput := range []bool{false, true} {
			var out bytes.Buffer
			err := exportDisk(t.Context(), &out, bytes.NewReader(data), int64(n), gzipOutput)
			if err != nil {
				t.Fatal(err)
			}
			var input io.Reader = &out
			if gzipOutput {
				z, err := gzip.NewReader(&out)
				if err != nil {
					t.Fatal(err)
				}
				if z.Comment != fmt.Sprintf(sizeComment, n) {
					t.Fatal(z.Comment)
				}
				input = z
			}
			b, err := io.ReadAll(input)
			if err != nil || !bytes.Equal(data, b) {
				t.Fatalf("%d, gzip=%v: read %d bytes: %v", n, gzipOutput, len(b), err)
			}
		}
	}
}

func TestVolumeStream(t *testing.T) {
	target := filepath.Join(t.TempDir(), "disk")
	commits := 0
	v := Volumes{
		Stage: func(name string, image bool, size int64) (*os.File, error) {
			if name != "incoming" || image || size != 17 {
				t.Fatalf("unexpected import: %s, %v, %d", name, image, size)
			}
			return os.Create(target)
		},
		Publish: func(f *os.File) error { commits++; return f.Sync() },
	}
	data := bytes.Repeat([]byte{0x9a}, 17)
	pack := func(comment string) []byte {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		z.Comment = comment
		z.Write(data)
		if err := z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	raw := pack("")
	packed := pack(fmt.Sprintf(sizeComment, len(data)))
	bad := bytes.Clone(packed)
	bad[len(bad)-5] ^= 1
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	const plain = "volume import incoming 17"
	const compressed = "volume import incoming --gzip"
	if ok, err := v.stream(t.Context(), "volume clone a b", false, nil, nil); ok || err != nil {
		t.Fatal("intercepted a shell command")
	}
	for _, test := range []struct {
		line    string
		payload []byte
		tty     bool
	}{
		{plain, data, true},
		{"volume import incoming", data, false},
		{"volume import incoming -1", data, false},
		{"volume import incoming 549755813889", data, false},
		{"image import incoming 301989889", data, false},
		{"volume import .files 17", data, false},
		{"volume import incoming --clone 17", data, false},
		{"volume export incoming 17", nil, false},
		{"volume export incoming --gzip --gzip", nil, false},
		{plain, data[:16], false},
		{plain, append(bytes.Clone(data), 0), false},
		{compressed, raw, false},
		{compressed, pack("Capybara volume of 17 bytes (extra)"), false},
		{compressed, bad, false},
		{compressed, packed[:len(packed)-1], false},
		{compressed, append(bytes.Clone(packed), raw...), false},
	} {
		ok, err := v.stream(t.Context(), test.line, test.tty, bytes.NewReader(test.payload), io.Discard)
		if !ok || err == nil || commits != 0 {
			t.Fatalf("invalid %s: %v %v, commits=%d", test.line, ok, err, commits)
		}
	}
	if _, err := v.stream(ctx, plain, false, bytes.NewReader(data), io.Discard); !errors.Is(err, context.Canceled) || commits != 0 {
		t.Fatal(err, commits)
	}
	if err := exportDisk(ctx, io.Discard, bytes.NewReader(data), 17, false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for line, payload := range map[string][]byte{plain: data, compressed: packed, plain + " --gzip": raw} {
		ok, err := v.stream(t.Context(), line, false, bytes.NewReader(payload), io.Discard)
		if !ok || err != nil {
			t.Fatalf("%s: %v %v", line, ok, err)
		}
		got, err := os.ReadFile(target)
		if err != nil || len(got) != 512 || !bytes.Equal(got[:17], data) || !bytes.Equal(got[17:], zeros[:512-17]) {
			t.Fatal("final sector", len(got), err)
		}
	}
	if commits != 3 {
		t.Fatal(commits)
	}
}
