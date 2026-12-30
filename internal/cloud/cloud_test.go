package cloud

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func newKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

var here = Hardware{"Hetzner", "42"}

// answers has what a server gets, by the end of the URL.
type answers map[string]string

func read(h Hardware, a answers) (*Instance, error) {
	return Read(context.Background(), func(_ context.Context, url string) ([]byte, error) {
		text, ok := a[strings.TrimPrefix(url, hetznerURL)]
		if !ok {
			return nil, ErrNone
		}
		return []byte(text), nil
	}, h)
}

func TestHetzner(t *testing.T) {
	a, b := newKey(t), newKey(t)
	// As the service answers, with the end of the line that a key had.
	in, err := read(here, answers{"instance-id": "42", "hostname": "Web-1.example.com\n",
		"public-keys": `["` + a + ` me@laptop\n","` + b + `","` + a + ` again"]`})
	if err != nil {
		t.Fatal(err)
	}
	if in.ID != "42" || in.Name != "web-1" || !slices.Equal(in.Keys, []string{a + " me@laptop", b}) {
		t.Fatalf("%+v", in)
	}
	for _, keys := range []string{"", "[]", "null", "\n"} {
		if in, err := read(here, answers{"instance-id": "42", "hostname": "-bad-", "public-keys": keys}); err != nil || len(in.Keys) != 0 || in.Name != "" {
			t.Fatal(in, err)
		}
	}
	if in, err := read(here, answers{"instance-id": "42"}); err != nil || len(in.Keys) != 0 || in.Name != "" {
		t.Fatal(in, err)
	}
}

func TestRefused(t *testing.T) {
	key := newKey(t)
	for name, a := range map[string]answers{
		"another server": {"instance-id": "43", "public-keys": `["` + key + `"]`},
		"no ID":          {"public-keys": `["` + key + `"]`},
		"options":        {"instance-id": "42", "public-keys": `["command=\"x\" ` + key + `"]`},
		"two in one":     {"instance-id": "42", "public-keys": `["` + key + `\n` + key + `"]`},
		"no key":         {"instance-id": "42", "public-keys": `["hello"]`},
		"page":           {"instance-id": "42", "public-keys": "<html>please log in</html>"},
	} {
		if in, err := read(here, a); err == nil {
			t.Errorf("%s: %+v", name, in)
		}
	}
	for _, h := range []Hardware{{}, {"QEMU", "42"}, {"hetzner", "42"}, {"Hetzner", ""}} {
		if in, err := read(h, answers{"instance-id": "42"}); err == nil {
			t.Errorf("%+v: %+v", h, in)
		}
	}
	if Known(Hardware{"QEMU", "42"}) || !Known(here) {
		t.Error("wrong cloud")
	}
}

func TestHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Write([]byte("fine"))
		case "/away":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/long":
			w.Write(make([]byte, maxAnswer+1))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	get := HTTP(srv.Client())
	if b, err := get(context.Background(), srv.URL+"/ok"); err != nil || string(b) != "fine" {
		t.Fatal(b, err)
	}
	for _, path := range []string{"/away", "/long", "/none"} {
		if _, err := get(context.Background(), srv.URL+path); err == nil || errors.Is(err, ErrNone) != (path == "/none") {
			t.Error(path)
		}
	}
}

func TestNext(t *testing.T) {
	for _, tc := range []struct {
		last string
		used bool
		want Step
	}{
		{"", false, Adopt}, {"", true, Remember}, {"42", true, Nothing}, {"42", false, Nothing}, {"41", true, Renew}, {"41", false, Renew},
	} {
		if got := Next("42", tc.last, tc.used); got != tc.want {
			t.Errorf("%+v: %d", tc, got)
		}
	}
}

func TestMerge(t *testing.T) {
	a, b := newKey(t), newKey(t)
	if got := string(Merge(nil, []string{a, b})); got != a+"\n"+b+"\n" {
		t.Fatal(got)
	}
	old := "# mine\n" + a + " laptop"
	if got := string(Merge([]byte(old), []string{a + " cloud", b})); got != old+"\n"+b+"\n" {
		t.Fatal(got)
	}
	if got := string(Merge([]byte(old), []string{a})); got != old {
		t.Fatal(got)
	}
}
