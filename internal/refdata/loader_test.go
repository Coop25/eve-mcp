package refdata

import (
	"archive/tar"
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/Coop25/eve-mcp/internal/store"
)

var files = map[string]string{
	"meta.json":   `{"build_time":"2026-12-20T00:00:00Z","sde":{"version":3142455}}`,
	"groups.json": `{"832":{"group_id":832,"category_id":6,"name":{"en":"Logistics","de":"L"}},"257":{"group_id":257,"category_id":16,"name":{"en":"Spaceship Command"}}}`,
	"types.json": `{"11987":{"type_id":11987,"name":{"en":"Guardian"},"group_id":832,"category_id":6,"published":true,"required_skills":{"3335":5,"12096":1},"mass":1.5},
		"3335":{"type_id":3335,"name":{"en":"Amarr Cruiser"},"group_id":257,"category_id":16,"published":true},
		"9":{"type_id":9,"name":{"de":"Namenlos"},"group_id":257,"category_id":16}}`,
	"skills.json":  `{"3335":{"type_id":3335,"primary_dogma_attribute_id":167,"secondary_dogma_attribute_id":168,"training_time_multiplier":5}}`,
	"regions.json": `{"1":{}}`,
}

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(xw)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = xw.Close()
	return buf.Bytes()
}

type server struct {
	*httptest.Server
	body   []byte
	status int
}

func newServer(t *testing.T, body []byte) *server {
	s := &server{body: body, status: 200}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "ua" {
			t.Errorf("User-Agent %q", r.Header.Get("User-Agent"))
		}
		w.WriteHeader(s.status)
		_, _ = w.Write(s.body)
	}))
	t.Cleanup(s.Close)
	return s
}

func newStore(t *testing.T) *store.Shared {
	st, err := store.OpenShared(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

var ctx = context.Background()

func TestLoad_ParsesTypesSkillsGroups(t *testing.T) {
	srv, st := newServer(t, archive(t, files)), newStore(t)
	loaded, err := Load(ctx, http.DefaultClient, srv.URL, "ua", st)
	if err != nil || !loaded {
		t.Fatalf("%v %v", loaded, err)
	}
	g, ok, err := st.TypeByName(ctx, "guardian")
	if err != nil || !ok || g.ID != 11987 || g.CategoryID != 6 || !g.Published || !maps.Equal(g.RequiredSkills, map[int32]int{3335: 5, 12096: 1}) {
		t.Errorf("%+v %v %v", g, ok, err)
	}
	skills, _ := st.RefSkills(ctx)
	if skills[3335] != (store.RefSkill{ID: 3335, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 5}) {
		t.Errorf("skills %v", skills)
	}
	groups, _ := st.GroupNameOfSkills(ctx)
	if groups[3335] != "Spaceship Command" {
		t.Errorf("groups %v", groups)
	}
	if b, _ := st.RefBuild(ctx); b != "3142455" {
		t.Errorf("build %q", b)
	}
	if _, ok, _ := st.TypeByID(ctx, 9); ok {
		t.Error("type without an English name kept")
	}
}

func TestLoad_SkipsSameBuild(t *testing.T) {
	srv, st := newServer(t, archive(t, files)), newStore(t)
	if _, err := Load(ctx, http.DefaultClient, srv.URL, "ua", st); err != nil {
		t.Fatal(err)
	}
	same := maps.Clone(files)
	same["types.json"] = `{"1":{"type_id":1,"name":{"en":"Other"},"group_id":832,"category_id":6}}`
	srv.body = archive(t, same)
	loaded, err := Load(ctx, http.DefaultClient, srv.URL, "ua", st)
	if err != nil || loaded {
		t.Fatalf("%v %v", loaded, err)
	}
	if _, ok, _ := st.TypeByName(ctx, "Guardian"); !ok {
		t.Error("same build was written again")
	}
}

func TestLoad_HTTPError(t *testing.T) {
	srv, st := newServer(t, archive(t, files)), newStore(t)
	if _, err := Load(ctx, http.DefaultClient, srv.URL, "ua", st); err != nil {
		t.Fatal(err)
	}
	next := maps.Clone(files)
	next["meta.json"] = `{"build_time":"later"}`
	delete(next, "skills.json")
	empty := maps.Clone(files)
	empty["meta.json"], empty["types.json"] = `{"build_time":"later"}`, `{}`
	for name, c := range map[string]struct {
		status int
		body   []byte
	}{
		"HTTP 503": {503, nil}, "not xz": {200, []byte("hello")}, "file missing": {200, archive(t, next)}, "no types": {200, archive(t, empty)},
	} {
		srv.status, srv.body = c.status, c.body
		if loaded, err := Load(ctx, http.DefaultClient, srv.URL, "ua", st); err == nil || loaded {
			t.Errorf("%s: %v %v", name, loaded, err)
		}
		if _, ok, _ := st.TypeByName(ctx, "Guardian"); !ok {
			t.Errorf("%s: previous data gone", name)
		}
	}
}
