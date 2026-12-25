package console

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/adrianliechti/capybara/internal/shell"
)

func TestShellCancel(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	r, w := io.Pipe()
	defer w.Close()
	defer r.Close()
	closing := errors.New("disconnected")
	cancel(closing)
	if err := (Remote{}).Shell(ctx, r, io.Discard, true); err != closing {
		t.Fatal(err)
	}
}

func TestShellLostInput(t *testing.T) {
	r, w := io.Pipe()
	defer r.Close()
	lost := errors.New("lost input")
	go func() {
		io.WriteString(w, "poweroff")
		w.CloseWithError(lost)
	}()
	c := Remote{Run: func(context.Context, string, string) (string, string, error) {
		t.Fatal("ran an incomplete command on disconnect")
		return "", "", nil
	}}
	if err := c.Shell(t.Context(), r, io.Discard, false); err != lost {
		t.Fatal(err)
	}
}

func TestShellDirectory(t *testing.T) {
	c := Remote{Run: func(_ context.Context, line, dir string) (string, string, error) {
		switch line {
		case "cd projects":
			if dir != shell.Home {
				t.Fatalf("starting directory %q", dir)
			}
			return "", dir + "/projects", nil
		case "cd missing":
			return "missing directory\n", "", ErrCommand
		case "pwd":
			return dir + "\n", dir, nil
		}
		t.Fatalf("unexpected command %q", line)
		return "", "", nil
	}}
	var out strings.Builder
	if err := c.Shell(t.Context(), strings.NewReader("cd projects\rcd missing\rpwd\rexit\r"), &out, true); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "capybara:/mnt/main> ") ||
		!strings.Contains(out.String(), "capybara:/mnt/main/projects> pwd\r\n/mnt/main/projects\r\n") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := c.Shell(t.Context(), strings.NewReader("pwd"), &out, false); err != nil || out.String() != "/mnt/main\n" {
		t.Fatalf("next session: %q %v", out.String(), err)
	}
}

func TestShellDetach(t *testing.T) {
	var out, sent strings.Builder
	c := Remote{
		Run: func(_ context.Context, line, dir string) (string, string, error) {
			if line != "pwd" {
				t.Fatalf("shell command %q", line)
			}
			return dir + "\n", dir, nil
		},
		Resolve: func(id string) (Target, error) { return Target{Name: id, ID: 2}, nil },
		Show: func(ctx context.Context, _ Target, _ io.Writer) error {
			<-ctx.Done()
			return ctx.Err()
		},
		Send: func(_ context.Context, target Target, data []byte) error {
			if target.Name != "app" || target.Follow {
				t.Fatalf("target %+v", target)
			}
			sent.Write(data)
			return nil
		},
	}
	if err := c.Shell(t.Context(), strings.NewReader("attach app\nls\n\x14pwd\nexit\n"), &out, false); err != nil {
		t.Fatal(err)
	}
	if sent.String() != "ls\n" || !strings.HasSuffix(out.String(), "/mnt/main\n") {
		t.Fatalf("sent %q, output %q", sent.String(), out.String())
	}
}

func TestExecRegistryInput(t *testing.T) {
	for _, command := range []string{"timmy login", "timmy compose login", "timmy registry login"} {
		t.Run(command, func(t *testing.T) {
			var out, sent strings.Builder
			done := make(chan struct{})
			c := Remote{
				Run: func(_ context.Context, line, dir string) (string, string, error) {
					if line != command+" --password-stdin -u me" {
						t.Fatal("unexpected command")
					}
					return "Started process 2 (timmy-123).\n", dir, nil
				},
				Show: func(ctx context.Context, target Target, _ io.Writer) error {
					select {
					case <-done:
						return ExitStatus(7)
					case <-ctx.Done():
						return ctx.Err()
					}
				},
				Send: func(_ context.Context, target Target, data []byte) error {
					if !target.Follow || target.ID != 2 || target.Name != "timmy-123" {
						t.Fatalf("target %+v", target)
					}
					sent.Write(data)
					if strings.HasSuffix(sent.String(), "\n") {
						close(done)
					}
					return nil
				},
			}
			err := c.Exec(t.Context(), command+" --password-stdin -u me", strings.NewReader("secret"), &out, false)
			if err != ExitStatus(7) || !strings.HasPrefix(sent.String(), "secret\n") || strings.Contains(out.String(), "secret") {
				t.Fatalf("result %v, sent %q, output %q", err, sent.String(), out.String())
			}
		})
	}
}
