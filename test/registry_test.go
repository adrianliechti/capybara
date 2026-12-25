//go:build integration

package test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// registry has images of containers, for a guest that reaches the host.
type registry struct {
	at      string // before the name of an image
	served  atomic.Int32
	mu      sync.Mutex
	content map[string][]byte
	types   map[string]string
	damaged map[string]bool // what arrives with a wrong byte
}

func (r *registry) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	r.served.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	name := q.URL.Path[strings.LastIndexByte(q.URL.Path, '/')+1:]
	if strings.HasSuffix(q.URL.Path, "/manifests/latest") {
		name = strings.Split(q.URL.Path, "/")[2]
	}
	data, ok := r.content[name]
	if q.URL.Path == "/v2/" {
		return
	} else if !ok {
		http.NotFound(w, q)
		return
	}
	w.Header().Set("Content-Type", r.types[name])
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	if r.damaged[name] {
		data = bytes.Clone(data)
		data[len(data)-5] ^= 1 // in the checksum of gzip
	}
	w.Write(data)
}

type object map[string]any

func (r *registry) put(kind string, data []byte) object {
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	r.content[digest], r.types[digest] = data, kind
	return object{"mediaType": kind, "digest": digest, "size": len(data)}
}

func (r *registry) putJSON(kind string, v any) object {
	data, _ := json.Marshal(v)
	return r.put(kind, data)
}

// layer packs files, whose headers may leave out what is obvious.
func layer(t *testing.T, files []tar.Header, contents map[string][]byte) (packed []byte, id string) {
	t.Helper()
	var raw, out bytes.Buffer
	w := tar.NewWriter(&raw)
	for _, h := range files {
		data := contents[h.Name]
		h.Size, h.Format = int64(len(data)), tar.FormatPAX
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Mode == 0 {
			h.Mode = 0o755
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		w.Write(data)
	}
	w.Close()
	z := gzip.NewWriter(&out)
	z.Write(raw.Bytes())
	z.Close()
	return out.Bytes(), fmt.Sprintf("sha256:%x", sha256.Sum256(raw.Bytes()))
}

const (
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	indexType    = "application/vnd.oci.image.index.v1+json"
	layerType    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// newRegistry has the image box, with a shell, and web, with a server that is
// not root. Both have BusyBox in two layers. Only what the CPU of the test needs
// is there, and the index of box names the other one first.
func newRegistry(t *testing.T, extra ...string) *registry {
	t.Helper()
	path := os.Getenv("TEST_BUSYBOX")
	if path == "" {
		t.Skip("run make test-timmy")
	}
	busybox, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r := &registry{content: map[string][]byte{}, types: map[string]string{}, damaged: map[string]bool{}}
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	r.at = strings.TrimPrefix(guestURL(server), "http://") + "/"

	link := func(name, to string) tar.Header {
		return tar.Header{Name: name, Linkname: to, Typeflag: tar.TypeSymlink}
	}
	dir := func(name string) tar.Header { return tar.Header{Name: name, Typeflag: tar.TypeDir} }
	files := []tar.Header{dir("bin/"), {Name: "bin/busybox"}, dir("etc/"), {Name: "etc/passwd", Mode: 0o644}, {Name: "etc/group", Mode: 0o644},
		{Name: "etc/motd", Mode: 0o644}, {Name: "etc/old", Mode: 0o644}, dir("srv/"), {Name: "srv/note", Mode: 0o600, Uid: 1000, Gid: 50}}
	for _, name := range []string{"sh", "cat", "ls", "id", "stat", "hostname", "uname", "nc", "wget", "date", "ps", "touch", "sync", "tty"} {
		files = append(files, link("bin/"+name, "busybox"))
	}
	first, firstID := layer(t, files, map[string][]byte{
		"bin/busybox": busybox, "etc/motd": []byte("first\n"), "etc/old": []byte("old\n"), "srv/note": []byte("mine\n"),
		"etc/passwd": []byte("root:x:0:0:root:/root:/bin/sh\nwww:x:1000:50::/srv:/bin/sh\n"), "etc/group": []byte("root:x:0:\nstaff:x:50:\nlog:x:51:www\n"),
	})
	second, secondID := layer(t, []tar.Header{{Name: "etc/.wh.old"}, {Name: "etc/motd", Mode: 0o644}, {Name: "etc/same", Linkname: "etc/motd", Typeflag: tar.TypeLink}},
		map[string][]byte{"etc/motd": []byte("second\n")})
	layers := []object{r.put(layerType, first), r.put(layerType, second)}
	ids := []string{firstID, secondID}
	build := func(arch string, config object, layers []object) object {
		description := r.putJSON("application/vnd.oci.image.config.v1+json", object{"os": "linux", "architecture": arch, "config": config,
			"rootfs": object{"type": "layers", "diff_ids": ids[:len(layers)]}})
		m := r.putJSON(manifestType, object{"schemaVersion": 2, "mediaType": manifestType, "config": description, "layers": layers})
		m["platform"] = object{"os": "linux", "architecture": arch}
		return m
	}
	arch := os.Getenv("TEST_ARCH")
	other := map[string]string{"arm64": "amd64", "amd64": "arm64"}[arch]
	missing := []object{{"mediaType": layerType, "digest": "sha256:" + strings.Repeat("0", 64), "size": 1}}
	shell := object{"Cmd": []string{"/bin/sh"}, "Env": []string{"PATH=/bin", "COLOR=green", "PS1=box# "}, "WorkingDir": "/srv"}
	index, _ := json.Marshal(object{"schemaVersion": 2, "mediaType": indexType, "manifests": []object{build(other, shell, missing), build(arch, shell, layers)}})
	r.content["box"], r.types["box"] = index, indexType
	reader := build(arch, object{"Env": []string{"PATH=/bin"}}, layers)
	r.content["reader"], r.types["reader"] = r.content[reader["digest"].(string)], manifestType
	// The two builds of BusyBox have different options for a server that stays.
	const serve = "nc -%s -p 8080 -e cat /etc/motd"
	web := build(arch, object{"User": "www", "Entrypoint": []string{"/bin/sh", "-c"}, "Env": []string{"PATH=/bin"},
		"Cmd": []string{"id; " + fmt.Sprintf(serve, "lk") + " 2>/dev/null || " + fmt.Sprintf(serve, "ll")}}, layers)
	r.content["web"], r.types["web"] = r.content[web["digest"].(string)], manifestType
	if slices.Contains(extra, "echo") {
		// Some BusyBox builds have no UDP netcat. Use the same test
		// service on both architectures.
		path := filepath.Join(t.TempDir(), "echo")
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", path, "./echo")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build echo: %v: %s", err, out)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data, id := layer(t, []tar.Header{{Name: "bin/serve"}}, map[string][]byte{"bin/serve": b})
		ids = append(ids, id)
		echo := build(arch, object{"Cmd": []string{"/bin/serve"}, "Env": []string{"PATH=/bin"}}, append(layers, r.put(layerType, data)))
		r.content["echo"], r.types["echo"] = r.content[echo["digest"].(string)], manifestType
		ids = ids[:len(layers)]
	}
	if !slices.Contains(extra, "big") {
		return r
	}
	// The files of big have 400 MiB, which is more than a guest's memory.
	files = files[:0]
	contents := map[string][]byte{}
	for i := range 400 {
		name := fmt.Sprintf("srv/%d", i)
		files, contents[name] = append(files, tar.Header{Name: name}), make([]byte, 1<<20)
	}
	large, largeID := layer(t, files, contents)
	ids = append(ids, largeID)
	big := build(arch, shell, append(layers, r.put(layerType, large)))
	r.content["big"], r.types["big"] = r.content[big["digest"].(string)], manifestType
	return r
}

// damage has the second layer arrive with a mistake, or not any more.
func (r *registry) damage(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, kind := range r.types {
		if kind == layerType && len(r.content[name]) < 4096 {
			r.damaged[name] = on
		}
	}
}
