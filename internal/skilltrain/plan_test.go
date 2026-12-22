package skilltrain

import (
	"slices"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/store"
)

var planSkills = map[int32]store.RefSkill{
	1: {ID: 1, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 1},
	2: {ID: 2, PrimaryAttr: 165, SecondaryAttr: 166, Rank: 1},
	3: {ID: 3, PrimaryAttr: 167, SecondaryAttr: 168, Rank: 5},
}

func TestSteps_LevelByLevelWithPartialSP(t *testing.T) {
	got := Steps([]Requirement{{2, 1}, {1, 4}, {3, 2}}, map[int32]int{1: 2, 3: 3}, map[int32]int64{1: 10000, 3: 40000}, planSkills)
	// Skill 1 has more SP than level 3 needs: that level is free, and some of level 4 is done.
	if want := []Step{{2, 1, 250}, {1, 3, 0}, {1, 4, 35255}}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTotal(t *testing.T) {
	if got := Total([]Step{{1, 1, 375}, {2, 1, 275}}, planSkills, attrs); got != 20*time.Minute {
		t.Errorf("got %v", got)
	}
	if got := Total([]Step{{1, 1, 375}}, planSkills, store.Attributes{}); got != 0 {
		t.Errorf("without attributes: %v", got)
	}
}

func TestBestRemap(t *testing.T) {
	none := store.Attributes{}
	best, total := BestRemap([]Step{{1, 5, 256000}}, planSkills, none)
	if want := (store.Attributes{Charisma: 17, Intelligence: 17, Memory: 17, Perception: 27, Willpower: 21}); best != want {
		t.Errorf("one pair: %+v", best)
	}
	if want := Total([]Step{{1, 5, 256000}}, planSkills, best); total != want {
		t.Errorf("total %v, want %v", total, want)
	}
	// Nothing that can be mapped is faster for a mix.
	mix := []Step{{1, 5, 256000}, {2, 5, 200000}}
	best, total = BestRemap(mix, planSkills, none)
	if sum(best) != 99 {
		t.Errorf("mix: %+v", best)
	}
	for _, other := range []store.Attributes{{Charisma: 17, Intelligence: 21, Memory: 17, Perception: 27, Willpower: 17}, {Charisma: 17, Intelligence: 24, Memory: 17, Perception: 24, Willpower: 17}, {Charisma: 17, Intelligence: 27, Memory: 21, Perception: 17, Willpower: 17}} {
		if Total(mix, planSkills, other) < total {
			t.Errorf("%+v is faster than %+v", other, best)
		}
	}
	_, with := BestRemap(mix, planSkills, store.Attributes{Perception: 5, Intelligence: 5})
	if with >= total {
		t.Error("implants don't help")
	}
}

func TestSplit(t *testing.T) {
	base := store.Attributes{Charisma: 17, Intelligence: 17, Memory: 17, Perception: 27, Willpower: 21}
	implants := store.Attributes{Perception: 4, Willpower: 3}
	booster := store.Attributes{Charisma: 10, Intelligence: 10, Memory: 10, Perception: 14, Willpower: 13}
	for name, c := range map[string]struct {
		a, implants, bonus store.Attributes
		ok                 bool
	}{
		"plain":                   {base, store.Attributes{}, store.Attributes{}, true},
		"with implants":           {With(base, implants), implants, implants, true},
		"implants not counted in": {base, implants, implants, true},
		"with a booster":          {With(base, booster), implants, booster, true},
		"unknown implants":        {With(base, implants), store.Attributes{}, store.Attributes{}, false},
		"nothing known":           {store.Attributes{}, store.Attributes{}, store.Attributes{}, false},
	} {
		b, bonus, ok := Split(c.a, c.implants)
		if ok != c.ok || ok && (b != base || bonus != c.bonus) {
			t.Errorf("%s: %+v %+v %v", name, b, bonus, ok)
		}
	}
}

func TestInjectors(t *testing.T) {
	for _, c := range []struct {
		total, need int64
		want        int
	}{{0, 0, 0}, {1_000_000, 500_000, 1}, {1_000_000, 500_001, 2}, {4_900_000, 900_000, 2}, {4_900_000, 900_001, 3}, {60_000_000, 600_000, 2}, {90_000_000, 300_000, 2}} {
		if got := Injectors(c.total, c.need); got != c.want {
			t.Errorf("%d + %d: %d, want %d", c.total, c.need, got, c.want)
		}
	}
}
