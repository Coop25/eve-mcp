package dogma

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// registry stands in for npm's.
type registry struct {
	*httptest.Server
	version, integrity, tarball string
	archive                     []byte
	status                      int
	downloads                   int
}

func packed(t *testing.T, name string, body []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z, err := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	must(t, err)
	w := tar.NewWriter(z)
	must(t, w.WriteHeader(&tar.Header{Name: "package/README.md", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg}))
	_, err = w.Write([]byte("hi"))
	must(t, err)
	must(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}))
	_, err = w.Write(body)
	must(t, err)
	must(t, w.Close())
	must(t, z.Close())
	return b.Bytes()
}

func newRegistry(t *testing.T, version string, archive []byte) *registry {
	sum := sha512.Sum512(archive)
	g := &registry{version: version, archive: archive, integrity: "sha512-" + base64.StdEncoding.EncodeToString(sum[:]), status: 200}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "test-agent" {
			t.Errorf("user agent %q", r.Header.Get("User-Agent"))
		}
		if r.URL.Path == "/sde.tgz" {
			g.downloads++
			_, _ = w.Write(g.archive)
			return
		}
		w.WriteHeader(g.status)
		_ = json.NewEncoder(w).Encode(map[string]any{"version": g.version, "dist": map[string]string{"tarball": g.tarball, "integrity": g.integrity}})
	}))
	t.Cleanup(g.Close)
	g.tarball = g.URL + "/sde.tgz"
	return g
}

func (g *registry) update(t *testing.T, e *Engine) (bool, error) {
	return e.Update(t.Context(), g.Client(), g.URL+"/latest", "test-agent")
}

func works(t *testing.T, e *Engine) {
	t.Helper()
	r, err := e.Check(t.Context(), Request{Fit: rifter, ShipStats: []string{"maxVelocity"}})
	must(t, err)
	near(t, "speed", r.Ship.Stats["maxVelocity"], 733.85, .01)
}

func TestUpdate_Loads(t *testing.T) {
	t.Parallel()
	data := shipData(t)
	dir := filepath.Join(t.TempDir(), "dogma")
	e := open(t, dir)
	g := newRegistry(t, "14.1.0", packed(t, dataInArchive, data))
	loaded, err := g.update(t, e)
	if must(t, err); !loaded || e.Build() == 0 {
		t.Fatalf("loaded %v, build %d", loaded, e.Build())
	}
	works(t, e)
	loaded, err = g.update(t, e)
	if must(t, err); loaded || g.downloads != 1 {
		t.Errorf("the same version: loaded %v after %d downloads", loaded, g.downloads)
	}

	again := open(t, dir)
	works(t, again)
	loaded, err = g.update(t, again)
	if must(t, err); loaded || g.downloads != 1 {
		t.Errorf("after a restart: loaded %v after %d downloads", loaded, g.downloads)
	}
}

func TestUpdate_Keeps(t *testing.T) {
	t.Parallel()
	data := shipData(t)
	good := packed(t, dataInArchive, data)
	for name, spoil := range map[string]func(*registry){
		"another checksum": func(g *registry) { g.integrity = "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64)) },
		"no checksum":      func(g *registry) { g.integrity = "" },
		"a weak checksum":  func(g *registry) { g.integrity = "sha1-2jmj7l5rSw0yVb/vlWAYkK/YBwk=" },
		"cut off":          func(g *registry) { *g = *resummed(g, good[:len(good)/2]) },
		"without the file": func(g *registry) { *g = *resummed(g, packed(t, "package/dist/other.dat", data)) },
		"not ship data":    func(g *registry) { *g = *resummed(g, packed(t, dataInArchive, bytes.Repeat([]byte("junk"), 1000))) },
		"half of it":       func(g *registry) { *g = *resummed(g, packed(t, dataInArchive, data[:len(data)/2])) },
		"HTTP 500":         func(g *registry) { g.status = 500 },
		"another host":     func(g *registry) { g.tarball = "http://localhost.invalid/sde.tgz" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			e := open(t, dir)
			_, err := newRegistry(t, "14.1.0", good).update(t, e)
			must(t, err)
			build := e.Build()
			bad := newRegistry(t, "14.2.0", good)
			spoil(bad)
			if loaded, err := bad.update(t, e); err == nil || loaded {
				t.Errorf("loaded %v, %v", loaded, err)
			}
			if e.Build() != build {
				t.Errorf("build %d, was %d", e.Build(), build)
			}
			works(t, e)
			works(t, open(t, dir))
			left, err := os.ReadDir(dir)
			if must(t, err); len(left) != 2 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func resummed(g *registry, archive []byte) *registry {
	sum := sha512.Sum512(archive)
	n := *g
	n.archive, n.integrity = archive, "sha512-"+base64.StdEncoding.EncodeToString(sum[:])
	return &n
}

func TestUpdate_TooBig(t *testing.T) {
	t.Parallel()
	e := open(t, t.TempDir())
	g := newRegistry(t, "14.1.0", packed(t, dataInArchive, make([]byte, maxData+1)))
	if loaded, err := g.update(t, e); err == nil || loaded {
		t.Errorf("loaded %v, %v", loaded, err)
	}
}

// A file that broke while the server was off costs a download, not the start.
func TestOpen_BrokenFile(t *testing.T) {
	t.Parallel()
	data := shipData(t)
	dir := t.TempDir()
	g := newRegistry(t, "14.1.0", packed(t, dataInArchive, data))
	_, err := g.update(t, open(t, dir))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, dataFile), []byte("broken"), 0o600))
	must(t, os.WriteFile(filepath.Join(dir, "sde-123.tmp"), []byte("half"), 0o600))
	e := open(t, dir)
	if e.Build() != 0 {
		t.Errorf("build %d", e.Build())
	}
	if _, err := os.Stat(filepath.Join(dir, "sde-123.tmp")); !os.IsNotExist(err) {
		t.Error("the half file is still there")
	}
	loaded, err := g.update(t, e)
	if must(t, err); !loaded {
		t.Error("not loaded again")
	}
	works(t, e)
}
