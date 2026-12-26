package store

import (
	"database/sql"
	_ "embed"
	"maps"
	"path/filepath"
	"reflect"
	"testing"
)

//go:embed testdata/ref_v1.sql
var refV1 string

// The file of an older server, or of a newer one, is made anew and empty.
func TestOpenRef_OtherVersion(t *testing.T) {
	for _, v := range []int{1, refVersion + 1} {
		path := filepath.Join(t.TempDir(), "r.db")
		f, err := openOrCreate(path, nil, refV1, v)
		must(t, err)
		must(t, f.write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO ref_types (id, name, group_id, category_id, published) VALUES (587, 'Rifter', 25, 6, 1); INSERT INTO ref_meta (id, build) VALUES (1, 'b1')`)
			return err
		}))
		must(t, f.Close())
		for range 2 { // the second time it is a file of this version
			r, err := OpenRef(path)
			must(t, err)
			b, err := r.RefBuild(ctx)
			if _, ok, terr := r.TypeByID(ctx, 587); b != "" || err != nil || ok || terr != nil {
				t.Errorf("version %d: build %q %v, old item there %v %v", v, b, err, ok, terr)
			}
			if _, err := r.MadeBy(ctx, []int32{587}); err != nil {
				t.Errorf("version %d: %v", v, err)
			}
			must(t, r.Close())
		}
		r, err := OpenRef(path)
		must(t, err)
		seedRef(t, r)
		must(t, r.Close())
		r, err = OpenRef(path)
		must(t, err)
		if b, _ := r.RefBuild(ctx); b != "b1" {
			t.Errorf("version %d: what was loaded is gone", v)
		}
		must(t, r.Close())
	}
}

func TestRefIndustry(t *testing.T) {
	s := newRef(t)
	ship := RefBlueprint{ID: 691, Activity: Manufacturing, Seconds: 6000, MaxRuns: 30, Materials: map[int32]int64{34: 32000}, Skills: map[int32]int{3380: 1}, Products: []RefProduct{{TypeID: 587, Quantity: 1, Probability: 1}}}
	invent := RefBlueprint{ID: 691, Activity: invention, Products: []RefProduct{{TypeID: 692, Quantity: 1, Probability: .3}}}
	t2, hidden := ship, ship
	t2.ID, t2.Products = 692, []RefProduct{{TypeID: 588, Quantity: 1, Probability: 1}}
	hidden.ID = 600 // makes the same, but is not in the game
	goo := RefBlueprint{ID: 700, Activity: Reaction, Seconds: 10800, Products: []RefProduct{{TypeID: 701, Quantity: 200, Probability: 1}}}
	must(t, s.ReplaceRef(ctx, "b", RefData{
		Types:      []RefType{{ID: 691, Published: true, Volume: 9, PackagedVolume: 2, Capacity: 3}, {ID: 600}},
		Skills:     []RefSkill{{ID: 3398, Rank: 8, JobTimeBonus: -1}},
		Blueprints: []RefBlueprint{hidden, ship, invent, t2, goo, {ID: 691, Activity: "research_material", Seconds: 2100}, {ID: 691, Activity: "research_time", Seconds: 1050}},
		Schematics: []RefSchematic{{ID: 65, Name: "Superconductors", Seconds: 3600, Inputs: map[int32]int64{2389: 40, 3645: 40}, Outputs: map[int32]int64{9838: 5}}},
		Systems:    []RefSystem{{ID: 30000142, Name: "Jita", Security: .9}},
		Planets:    []RefPlanet{{ID: 1, SystemID: 30000142, Number: 4}, {ID: 2, SystemID: 30000142, Number: 19}},
		Moons:      []RefMoon{{ID: 8, PlanetID: 1, Number: 4}, {ID: 9, PlanetID: 77, Number: 1}},
	}))
	if ty, err := s.Types(ctx, []int32{691, 5}); err != nil || len(ty) != 1 || ty[691].Volume != 9 || ty[691].PackagedVolume != 2 || ty[691].Capacity != 3 {
		t.Errorf("types %v %v", ty, err)
	}
	if k, _ := s.RefSkills(ctx); k[3398].JobTimeBonus != -1 {
		t.Errorf("skills %v", k)
	}
	made, err := s.MadeBy(ctx, []int32{587, 588, 692, 701, 34})
	if err != nil || len(made) != 3 || !reflect.DeepEqual(made[587], ship) || !made[588].Invented || made[701].Activity != Reaction || made[701].Products[0].Quantity != 200 {
		t.Errorf("made by %+v %v", made, err)
	}
	if r, err := s.ResearchSeconds(ctx, []int32{691, 700}); err != nil || len(r) != 1 || r[691] != [2]int64{2100, 1050} {
		t.Errorf("research %v %v", r, err)
	}
	if b, err := s.Blueprints(ctx, []int32{691, 700, 34}); err != nil || len(b) != 2 || !reflect.DeepEqual(b[691], ship) {
		t.Errorf("blueprints %+v %v", b, err)
	}
	if c, err := s.Schematics(ctx); err != nil || c[65].Seconds != 3600 || c[65].Inputs[3645] != 40 || c[65].Outputs[9838] != 5 {
		t.Errorf("schematics %v %v", c, err)
	}
	if y, ok, err := s.SystemByName(ctx, " jITA "); err != nil || !ok || y.ID != 30000142 {
		t.Errorf("system %v %v %v", y, ok, err)
	}
	if _, ok, err := s.SystemByName(ctx, "Nowhere"); ok || err != nil {
		t.Errorf("unknown system %v %v", ok, err)
	}
	if y, err := s.Systems(ctx, []int64{30000142, 5}); err != nil || !maps.Equal(y, map[int64]RefSystem{30000142: {ID: 30000142, Name: "Jita", Security: .9}}) {
		t.Errorf("systems %v %v", y, err)
	}
	if n, err := s.PlanetNames(ctx, []int64{1, 2, 3}); err != nil || !maps.Equal(n, map[int64]string{1: "Jita IV", 2: "Jita XIX"}) {
		t.Errorf("planets %v %v", n, err)
	}
	if n, err := s.MoonNames(ctx, []int64{8, 9, 10}); err != nil || !maps.Equal(n, map[int64]string{8: "Jita IV - Moon 4"}) {
		t.Errorf("moons %v %v", n, err)
	}
	must(t, s.ReplaceRefData(ctx, "c", nil, nil))
	if made, _ := s.MadeBy(ctx, []int32{587}); len(made) != 0 {
		t.Error("old blueprints kept")
	}
	all := Attributes{Charisma: 1, Intelligence: 2, Memory: 3, Perception: 4, Willpower: 5}
	must(t, s.ReplaceRef(ctx, "d", RefData{Types: []RefType{{ID: 9899, Slot: 12}}, Implants: []RefImplant{{ID: 9899, Bonus: all}}}))
	if b, err := s.ImplantBonuses(ctx, []int32{9899}); err != nil || b[9899] != all {
		t.Errorf("implants %v %v", b, err)
	}
	must(t, s.ReplaceRefData(ctx, "e", []RefType{{ID: 9899}}, nil))
	if b, err := s.ImplantBonuses(ctx, []int32{9899}); err != nil || b[9899] != (Attributes{}) {
		t.Errorf("old implants kept: %v %v", b, err)
	}
}
