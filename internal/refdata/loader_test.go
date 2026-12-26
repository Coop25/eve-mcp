package refdata

import (
	"archive/tar"
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ulikunitz/xz"

	"github.com/Coop25/eve-mcp/internal/store"
)

var files = map[string]string{
	"meta.json":   `{"build_time":"2026-12-20T00:00:00Z","sde":{"version":3142455}}`,
	"groups.json": `{"832":{"group_id":832,"category_id":6,"name":{"en":"Logistics","de":"L"}},"257":{"group_id":257,"category_id":16,"name":{"en":"Spaceship Command"}}}`,
	"types.json": `{"11987":{"type_id":11987,"name":{"en":"Guardian"},"group_id":832,"category_id":6,"published":true,"required_skills":{"3335":5,"12096":1},"mass":1.5,"market_group_id":438,"volume":115000,"packaged_volume":10000,"capacity":465},
		"3335":{"type_id":3335,"name":{"en":"Amarr Cruiser"},"group_id":257,"category_id":16,"published":true,"dogma_attributes":{"180":{"attribute_id":180,"value":167},"1982":{"attribute_id":1982,"value":-1}}},
		"26914":{"type_id":26914,"name":{"en":"Repairer"},"group_id":325,"category_id":7,"dogma_attributes":{"178":{"attribute_id":178,"value":9}},"dogma_effects":{"16":{"effect_id":16,"is_default":false},"12":{"effect_id":12,"is_default":false}}},
		"9899":{"type_id":9899,"name":{"en":"Ocular Filter"},"group_id":300,"category_id":20,"dogma_attributes":{"175":{"attribute_id":175,"value":0},"178":{"attribute_id":178,"value":3.0}}},
		"3339":{"type_id":3339,"name":{"en":"Hardwiring"},"group_id":300,"category_id":20},
		"9":{"type_id":9,"name":{"de":"Namenlos"},"group_id":257,"category_id":16}}`,
	"skills.json":  `{"3335":{"type_id":3335,"primary_dogma_attribute_id":167,"secondary_dogma_attribute_id":168,"training_time_multiplier":5}}`,
	"stars.json":   `{"1":{}}`,
	"regions.json": `{"10000002":{"region_id":10000002,"name":{"en":"The Forge"}}}`,
	"blueprints.json": `{"11988":{"blueprint_type_id":11988,"max_production_limit":10,"activities":{"copying":{"time":4800},
		"manufacturing":{"time":120000,"materials":{"11399":{"type_id":11399,"quantity":150}},"products":{"11987":{"type_id":11987,"quantity":1}},"required_skills":{"3380":5}}}},
		"683":{"blueprint_type_id":683,"max_production_limit":15,"activities":{"invention":{"time":5,"materials":{"20416":{"type_id":20416,"quantity":2}},"products":{"11988":{"type_id":11988,"quantity":1,"probability":0.3}}}}}}`,
	"schematics.json":       `{"65":{"schematic_id":65,"cycle_time":3600,"name":{"en":"Superconductors"},"materials":{"2389":{"type_id":2389,"quantity":40}},"products":{"9838":{"type_id":9838,"quantity":5}}}}`,
	"solar_systems.json":    `{"30000142":{"solar_system_id":30000142,"name":{"en":"Jita"},"security_status":0.945913,"region_id":10000002},"30002187":{"name":{"en":"Amarr"},"security_status":1,"region_id":10000043}}`,
	"planets.json":          `{"40009082":{"planet_id":40009082,"solar_system_id":30000142,"celestial_index":4,"type_id":11},"40139403":{"solar_system_id":30002187,"celestial_index":8}}`,
	"moons.json":            `{"40009087":{"moon_id":40009087,"solar_system_id":30000142,"celestial_index":4,"orbit_id":40009082,"orbit_index":3,"type_id":14}}`,
	"npc_corporations.json": `{"1000035":{"name":{"en":"Caldari Navy"}},"1000166":{"name":{"en":"Emperor Family Academy"}}}`,
	"stargates.json":        `{"50001248":{"solar_system_id":30000142,"destination":{"solar_system_id":30002187,"stargate_id":5}},"5":{"solar_system_id":30002187,"destination":{"solar_system_id":30000142,"stargate_id":50001248}}}`,
	"npc_stations.json": `{"60003760":{"solar_system_id":30000142,"orbit_id":40009087,"owner_id":1000035,"operation_id":14,"use_operation_name":true},
		"60008494":{"solar_system_id":30002187,"orbit_id":40139403,"owner_id":1000166,"operation_id":2,"use_operation_name":false}}`,
	"station_operations.json": `{"14":{"operation_name":{"en":"Assembly Plant"},"services":[7,14]},"2":{"operation_name":{"en":"School"},"services":[15]}}`,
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

func newStore(t *testing.T) *store.Ref {
	st, err := store.OpenRef(filepath.Join(t.TempDir(), "t.db"))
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
	if err != nil || !ok || g.ID != 11987 || g.CategoryID != 6 || !g.Published || g.Volume != 115000 || g.PackagedVolume != 10000 || g.Capacity != 465 || !maps.Equal(g.RequiredSkills, map[int32]int{3335: 5, 12096: 1}) {
		t.Errorf("%+v %v %v", g, ok, err)
	}
	skills, _ := st.RefSkills(ctx)
	if skills[3335] != (store.RefSkill{ID: 3335, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 5, JobTimeBonus: -1}) {
		t.Errorf("skills %v", skills)
	}
	if b, err := st.ImplantBonuses(ctx, []int32{9899, 3339, 26914, 5}); err != nil || !maps.Equal(b, map[int32]store.Attributes{9899: {Perception: 3}, 3339: {}, 26914: {}}) {
		t.Errorf("implants %v %v", b, err)
	}
	if m, _, err := st.TypeByID(ctx, 26914); err != nil || m.Slot != 12 || g.Slot != 0 {
		t.Errorf("slots %d and %d, %v", m.Slot, g.Slot, err)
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
	made, err := st.MadeBy(ctx, []int32{11987})
	if b := made[11987]; err != nil || b.ID != 11988 || b.Activity != store.Manufacturing || b.Seconds != 120000 || b.MaxRuns != 10 || b.Materials[11399] != 150 || b.Skills[3380] != 5 || !b.Invented {
		t.Errorf("blueprint %+v %v", b, err)
	}
	if c, err := st.Schematics(ctx); err != nil || c[65].Seconds != 3600 || c[65].Inputs[2389] != 40 || c[65].Outputs[9838] != 5 {
		t.Errorf("schematics %v %v", c, err)
	}
	if y, ok, err := st.SystemByName(ctx, "jita"); err != nil || !ok || y.ID != 30000142 || y.Security != 0.945913 {
		t.Errorf("system %v %v %v", y, ok, err)
	}
	if r, ok, err := st.RegionByName(ctx, "the forge"); err != nil || !ok || r.ID != 10000002 || g.MarketGroup != 438 {
		t.Errorf("region %v %v %v, market group %d", r, ok, err, g.MarketGroup)
	}
	if s, err := st.StationsIn(ctx, []int64{30000142, 30002187}); err != nil || !slices.Equal(s, []store.RefStation{
		{ID: 60008494, SystemID: 30002187, Name: "Amarr VIII (Oris) - Emperor Family Academy", Laboratory: true},
		{ID: 60003760, SystemID: 30000142, Name: "Jita IV - Moon 3 - Caldari Navy Assembly Plant", Market: true, Factory: true}}) {
		t.Errorf("stations %+v %v", s, err)
	}
	if g, err := st.Gates(ctx); err != nil || len(g) != 2 || !slices.Equal(g[30000142], []int64{30002187}) {
		t.Errorf("gates %v %v", g, err)
	}
	if n, err := st.PlanetNames(ctx, []int64{40009082}); err != nil || n[40009082] != "Jita IV" {
		t.Errorf("planets %v %v", n, err)
	}
	if n, err := st.MoonNames(ctx, []int64{40009087}); err != nil || n[40009087] != "Jita IV - Moon 3" {
		t.Errorf("moons %v %v", n, err)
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
	delete(next, "planets.json")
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
