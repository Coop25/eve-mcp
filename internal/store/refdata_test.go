package store

import (
	"maps"
	"testing"
)

func seedRef(t *testing.T, s *Shared) {
	t.Helper()
	must(t, s.ReplaceRefData(ctx, "b1", []RefType{
		{ID: 1, Name: "Guardian", GroupID: 832, GroupName: "Logistics", CategoryID: 6, Published: false},
		{ID: 11987, Name: "Guardian", GroupID: 832, GroupName: "Logistics", CategoryID: 6, Published: true, RequiredSkills: map[int32]int{3335: 5, 12096: 1}},
		{ID: 3335, Name: "Amarr Cruiser", GroupID: 257, GroupName: "Spaceship Command", CategoryID: 16, Published: true},
	}, []RefSkill{{ID: 3335, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 5}}))
}

func TestTypeByName_PrefersPublished(t *testing.T) {
	s := newShared(t)
	seedRef(t, s)
	got, ok, err := s.TypeByName(ctx, "  guARDian ")
	if err != nil || !ok || got.ID != 11987 || !maps.Equal(got.RequiredSkills, map[int32]int{3335: 5, 12096: 1}) || got.CategoryID != 6 || got.GroupID != 832 {
		t.Fatalf("%+v %v %v", got, ok, err)
	}
	if _, ok, err := s.TypeByName(ctx, "Nope"); ok || err != nil {
		t.Fatalf("unknown name: %v %v", ok, err)
	}
}

func TestRefData_LookupsAndReplace(t *testing.T) {
	s := newShared(t)
	if b, err := s.RefBuild(ctx); b != "" || err != nil {
		t.Fatalf("fresh build %q %v", b, err)
	}
	seedRef(t, s)
	if b, _ := s.RefBuild(ctx); b != "b1" {
		t.Errorf("build %q", b)
	}
	if ty, ok, err := s.TypeByID(ctx, 3335); err != nil || !ok || ty.Name != "Amarr Cruiser" {
		t.Errorf("TypeByID %+v %v %v", ty, ok, err)
	}
	if n, err := s.TypeNames(ctx, []int32{3335, 11987, 5}); err != nil || !maps.Equal(n, map[int32]string{3335: "Amarr Cruiser", 11987: "Guardian"}) {
		t.Errorf("TypeNames %v %v", n, err)
	}
	if n, err := s.TypeNames(ctx, nil); err != nil || len(n) != 0 {
		t.Errorf("TypeNames(nil) %v %v", n, err)
	}
	if g, err := s.GroupNameOfSkills(ctx); err != nil || !maps.Equal(g, map[int32]string{3335: "Spaceship Command"}) {
		t.Errorf("groups %v %v", g, err)
	}
	if r, err := s.RefSkills(ctx); err != nil || len(r) != 1 || r[3335] != (RefSkill{ID: 3335, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 5}) {
		t.Errorf("skills %v %v", r, err)
	}
	must(t, s.ReplaceRefData(ctx, "b2", []RefType{{ID: 5, Name: "Rifter"}}, nil))
	if _, ok, _ := s.TypeByID(ctx, 3335); ok {
		t.Error("old types kept")
	}
	if b, _ := s.RefBuild(ctx); b != "b2" {
		t.Errorf("build %q", b)
	}
}
