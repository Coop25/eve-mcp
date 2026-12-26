package industry

import (
	"maps"
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6*max(1, math.Abs(b)) }

// Worked out by hand from the formula: max(runs, up(round(base x runs x (1 - ME%) x facility, 2))).
func TestMaterial(t *testing.T) {
	for _, c := range []struct {
		base, runs int64
		me         int
		facility   float64
		want       int64
	}{
		{32000, 1, 0, 1, 32000},
		{32000, 10, 10, 1, 288000},
		{6000, 10, 10, .99, 53460},         // 60000 x 0.9 x 0.99
		{6000, 10, 10, .99 * .98, 52391},   // 52390.8
		{2500, 10, 10, .99 * .98, 21830},   // 21829.5
		{75, 1, 2, 1, 74},                  // 73.5
		{75, 10, 2, 1, 735},                // a long job loses less to rounding than ten short ones
		{1, 5, 10, 1, 5},                   // 4.5, but one per run at least
		{10, 1, 10, 1, 9},                  // not 10 from 9.000000000000002
		{3, 1, 10, 1, 3},                   // 2.7
		{3, 10, 10, 1, 27},                 // exactly
		{100, 10, 0, 1, 1000},              // reactions have no ME
		{33, 7, 9, .99, 209},               // 208.1079
		{1111, 1000, 10, 1, 999900},        // exactly
		{150, 3, 4, .99 * .976, 418},       // 417.41568
		{1, 1000, 10, .99 * .958, 1000},    // 853.578
		{24000, 1, 7, .99 * .958, 21169},   // 21168.7344
		{20, 1, 5, .99999999, 19},          // 18.99999981 rounds to 19.00
		{1000, 1, 10, 1.000001, 900},       // 900.0009 rounds to 900.00
		{1000, 1, 10, 1.0000112, 901},      // 900.01008 does not
		{5000000, 200, 10, 1, 900000000},   // titans
		{5000000, 200, 0, 1, 1000000000},   // and more than 32 bits come close
		{5000000, 2000, 0, 1, 10000000000}, // and more
	} {
		if got := Material(c.base, c.runs, c.me, c.facility); got != c.want {
			t.Errorf("%+v: %d", c, got)
		}
	}
}

func TestSeconds(t *testing.T) {
	no := func(int32) float64 { return 0 }
	perLevel := func(id int32) float64 {
		if id == SkillIndustry {
			return 0
		}
		return -1
	}
	levels := map[int32]int{SkillIndustry: 5, SkillAdvancedIndustry: 4, SkillReactions: 3, 11: 4, 12: 5}
	for name, c := range map[string]struct{ got, want float64 }{
		"no skills":  {Seconds(6000, 0, 1, SkillTime(false, nil, nil, no)), 6000},
		"tech 1":     {Seconds(6000, 20, .85, SkillTime(false, levels, map[int32]int{SkillIndustry: 1}, perLevel)), 2872.32}, // 6000 x .8 x .85 x .8 x .88
		"tech 2":     {Seconds(240000, 4, 1, SkillTime(false, levels, map[int32]int{11: 1, 12: 1}, perLevel)), 147927.86},    // 240000 x .96 x .8 x .88 x .96 x .95
		"a reaction": {Seconds(10800, 0, .75, SkillTime(true, levels, map[int32]int{SkillReactions: 2}, no)), 7128},          // 10800 x .75 x .88
	} {
		if math.Abs(c.got-c.want) > .5 {
			t.Errorf("%s: %v, want %v", name, c.got, c.want)
		}
	}
	if d := Duration(1e15); d <= 0 {
		t.Errorf("%v", d)
	}
	if d := Duration(2872.32); d.Seconds() != 2873 {
		t.Errorf("%v", d)
	}
}

// The last level of a Rifter's blueprint takes 59 days, all of them 102.
func TestResearch(t *testing.T) {
	if got := Research(2100) / 86400; math.Abs(got-102.24) > .01 {
		t.Errorf("%v days", got)
	}
	if Research(0) != 0 {
		t.Error("nothing takes time")
	}
}

func TestJobCost(t *testing.T) {
	// 32000 x 4 + 6000 x 10 = 188000 a run; efficiency plays no part.
	v, missing := Value(map[int32]int64{34: 32000, 35: 6000}, 10, map[int32]float64{34: 4, 35: 10})
	if v != 1880000 || len(missing) != 0 {
		t.Errorf("value %v, missing %v", v, missing)
	}
	if v, missing := Value(map[int32]int64{34: 1, 36: 5}, 1, map[int32]float64{34: 4}); v != 4 || len(missing) != 1 || missing[0] != 36 {
		t.Errorf("value %v, missing %v", v, missing)
	}
	// Index 5 % less 3 %, tax 0.25 % and surcharge 4 %: 9.1 % of 1880000.
	if c := JobCost(1880000, .05, .97, .0025); c != 171080 {
		t.Errorf("cost %v", c)
	}
	if !near(SalesTax(5), .03375) || !near(SalesTax(0), .075) || !near(BrokerFee(5), .015) || !near(BrokerFee(0), .03) {
		t.Errorf("fees %v %v", SalesTax(5), BrokerFee(5))
	}
}

func TestFacilities(t *testing.T) {
	if f := Facilities(false)["raitaru"]; f != (Facility{"raitaru", .99, .85, .97}) {
		t.Errorf("%+v", f)
	}
	if m, r := Facilities(false)["tatara"], Facilities(true); m.Time != 1 || r["tatara"].Time != .75 || r["sotiyo"].Material != 1 {
		t.Errorf("%+v %+v", m, r)
	}
}

const a, b, c, d = 1, 2, 3, 4

// a takes 10 b and 4 c; four b take 3 d and one c; c takes 2 d.
var recipes = map[int32]Recipe{
	a: {Product: a, PerRun: 1, Materials: map[int32]int64{b: 10, c: 4}},
	b: {Product: b, PerRun: 4, Materials: map[int32]int64{d: 3, c: 1}},
	c: {Product: c, PerRun: 1, Materials: map[int32]int64{d: 2}},
}

func plain(r Recipe) How {
	return How{Material: 1, Seconds: map[int32]float64{a: 100, b: 10, c: 1}[r.Product]}
}

func TestMake_Components(t *testing.T) {
	stock := map[int32]int64{a: 99, b: 5, d: 10}
	p := Make(a, 3, recipes, stock, plain)
	// 30 b, 5 are there: 7 runs make 28. 12 + 7 c: 19 runs. 21 + 38 d, 10 are there.
	if len(p.Jobs) != 3 || p.Jobs[0].Product != a || p.Jobs[0].Runs != 3 || p.Jobs[1].Product != b || p.Jobs[1].Runs != 7 || p.Jobs[1].Needed != 25 || p.Jobs[2].Product != c || p.Jobs[2].Runs != 19 {
		t.Errorf("jobs %+v", p.Jobs)
	}
	if !maps.Equal(p.Buy, map[int32]int64{d: 49}) || !maps.Equal(p.Stock, map[int32]int64{b: 5, d: 10}) {
		t.Errorf("buy %v, stock %v", p.Buy, p.Stock)
	}
	if p.Shortest != 300+70+19 {
		t.Errorf("shortest %v", p.Shortest)
	}
	if stock[b] != 5 {
		t.Error("the caller's stock was changed")
	}
}

func TestMake_BuyComponents(t *testing.T) {
	p := Make(a, 3, map[int32]Recipe{a: recipes[a]}, map[int32]int64{b: 100}, plain)
	if len(p.Jobs) != 1 || !maps.Equal(p.Buy, map[int32]int64{c: 12}) || p.Stock[b] != 30 {
		t.Errorf("%+v", p)
	}
}

// A copy of 2 runs makes 5 runs three jobs, each rounded by itself.
func TestMake_SplitJobs(t *testing.T) {
	r := map[int32]Recipe{a: {Product: a, PerRun: 1, Materials: map[int32]int64{b: 3}}}
	p := Make(a, 5, r, nil, func(Recipe) How { return How{ME: 10, MaxRuns: 2, Material: 1, Seconds: 60} })
	if j := p.Jobs[0]; j.Jobs != 3 || j.PerJob != 2 || j.Seconds != 300 || j.Longest != 120 {
		t.Errorf("%+v", j)
	}
	if p.Buy[b] != 6+6+3 { // 5.4, 5.4, 2.7; one job of 5 would take 14
		t.Errorf("buy %v", p.Buy)
	}
}

func TestMake_Circle(t *testing.T) {
	p := Make(a, 1, map[int32]Recipe{a: {Product: a, PerRun: 1, Materials: map[int32]int64{b: 1}}, b: {Product: b, PerRun: 1, Materials: map[int32]int64{a: 1}}}, nil, plain)
	if len(p.Jobs) != 2 || p.Buy[a] != 1 {
		t.Errorf("%+v", p)
	}
}
