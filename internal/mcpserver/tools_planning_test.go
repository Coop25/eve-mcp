package mcpserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

// planningToolNames are the tools of tools_skill_rank.go that TestPublic_ToolSet expects.
var planningToolNames = []string{"plan_mining_fleet", "rank_skills", "review_assets", "shopping_list", "find_opportunities"}

// planningCalls are calls that work, for TestIsolation_Tools.
var planningCalls = map[string]map[string]any{
	"plan_mining_fleet": {"fit": "[Rifter, x]"}, "rank_skills": {"goal": "industry", "character": "Zed"},
	"review_assets": {}, "shopping_list": {"items": "Rifter"}, "find_opportunities": {},
}

const (
	veldspar2   = 62516 // compressed
	miningSkill = 3386
	industryS   = 3380
)

// miners are Zed, Abe and Kim, with Mining at 1, 2 and 3. A Digger's laser
// mines 100 m³ and its drone 10 m³ a minute, and 10% more for each level.
func miners(t *testing.T) *caller {
	c := characterSetup(t)
	skill := func(id int32, name string, need map[int32]int) store.RefType {
		return store.RefType{ID: id, Name: name, CategoryID: 16, Published: true, RequiredSkills: need}
	}
	attrs := func(id int32, rank int) store.RefSkill {
		return store.RefSkill{ID: id, PrimaryAttr: 166, SecondaryAttr: 165, Rank: rank}
	}
	must(t, c.ref.ReplaceRef(ctx, "mine", store.RefData{Types: []store.RefType{
		{ID: 1, Name: "Digger", CategoryID: 6, Published: true}, {ID: 2, Name: "Laser", CategoryID: 7, Published: true}, {ID: 3, Name: "Drone", CategoryID: 18, Published: true}, {ID: 4, Name: "Burst", CategoryID: 7, Published: true},
		{ID: veldspar, Name: "Veldspar", CategoryID: 25, Volume: .1, Published: true}, {ID: veldspar2, Name: "Compressed Veldspar", CategoryID: 25, Volume: .001, Published: true}, {ID: tritanium, Name: "Tritanium", CategoryID: 4, Volume: .01, Published: true},
		skill(miningSkill, "Mining", nil), skill(10, "Astrogeology", map[int32]int{miningSkill: 4}), skill(11, "Cooking", nil), skill(industryS, "Industry", nil), skill(3387, "Mass Production", map[int32]int{industryS: 3}), skill(12, "Mass Mining", map[int32]int{miningSkill: 4}),
	}, Skills: []store.RefSkill{attrs(miningSkill, 1), attrs(10, 3), attrs(11, 1), attrs(industryS, 1), attrs(3387, 2), attrs(12, 1)}}))
	for id, name := range []string{1: "Zed", 2: "Abe", 3: "Kim"} {
		if id > 0 {
			seedChar(t, c.st, int64(id), name, store.SkillRow{SkillID: miningSkill, TrainedLevel: id, ActiveLevel: id, SP: 250})
			c.put(int64(id), "implants", `[]`)
		}
	}
	c.fits.answer = func(r dogma.Request) (dogma.Result, error) {
		out := dogma.Result{Ship: dogma.Part{TypeID: 1, Stats: map[string]float64{"generalMiningHoldCapacity": 1000}}}
		if strings.Contains(r.Fit, "Boss") {
			out.Items = []dogma.Item{{Part: dogma.Part{TypeID: 4, Stats: map[string]float64{"warfareBuff1ID": 24, "warfareBuff1Value": -20}}, Slot: "high", Quantity: 1, Charge: 9, Active: true}}
			if strings.Contains(r.Fit, "Overloaded") {
				v := dogma.Violation{}
				v.Rule.Type, v.Rule.Resource, v.Rule.Used, v.Rule.Available = "resource", "cpu", 500, 400
				out.Violations = append(out.Violations, v)
			}
			return out, nil
		}
		bonus := (1 + .1*float64(r.Skills[miningSkill])) * (1 + .05*float64(r.Skills[10]))
		if strings.Contains(r.Fit, "Better") {
			bonus *= 2
		}
		item := func(id int32, slot string, m3 float64) dogma.Item {
			return dogma.Item{Part: dogma.Part{TypeID: id, Stats: map[string]float64{mined: m3 * bonus, cycle: 60_000}}, Slot: slot, Quantity: 1, Active: true}
		}
		out.Items = []dogma.Item{item(2, "high", 100), item(3, "drone_bay", 10)}
		if strings.Contains(r.Fit, "Hard") && r.Skills[miningSkill] < 2 {
			v := dogma.Violation{}
			v.Rule.Type, v.Rule.TypeID, v.Rule.Level, v.Rule.Required = "skill", miningSkill, r.Skills[miningSkill], 2
			out.Violations = append(out.Violations, v)
		}
		return out, nil
	}
	c.m.averages = map[int32]float64{1: 9e6, 2: 1e6}
	c.m.jita = map[int32]market.Quote{veldspar: {Buy: 10, BuyVolume: 1e9}, veldspar2: {Buy: 12, BuyVolume: 1e5}}
	return c
}

func TestMiningFleet(t *testing.T) {
	c := miners(t)
	out := c.ok("plan_mining_fleet", map[string]any{"fit": "[Digger, x]\nLaser\n", "booster_fit": "[Digger, Boss]\nBurst\n", "booster": "Kim", "ore": "veldspar",
		"trip_minutes": 5, "belt_m3": 50000, "hours": 2, "more_ships": 2, "compare_with": "[Digger, Better]\nLaser\nMystery\n"})
	clean(t, out)
	m := list(out["miners"])
	if len(m) != 3 || m[0]["character"] != "Abe" || m[1]["character"] != "Zed" || m[2]["role"] != "booster" || m[2]["m3_per_hour"] != 0.0 {
		t.Fatalf("%v", m)
	}
	// Zed: 60 x 110 x 1.1 alone; boosted the laser is 1/0.8 faster, the drone is not.
	if z := m[1]; z["m3_per_hour_without_boosts"] != 7260.0 || z["m3_per_hour"] != 8910.0 || z["minutes_to_fill_hold"] != 7.48 || z["practical_m3_per_hour"] != 4806.83 || z["m3_per_hour_all_skills_5"] != 15187.5 {
		t.Errorf("%v", z)
	}
	f := out["fleet"].(map[string]any)
	if out["mining_cycle_change_percent"] != -20.0 || f["m3_per_hour"] != 18630.0 || f["isk_per_hour"] != 18630*120.0 {
		t.Errorf("%v", f)
	}
	practical := f["practical_m3_per_hour"].(float64)
	if o := out["ore"].(map[string]any); o["sold_as"] != "compressed" || o["isk_per_m3_mined"] != 120.0 {
		t.Errorf("%v", o)
	}
	if h := out["hours_until_belt_is_empty"].(float64); h != round2(50000/practical) {
		t.Errorf("%v", h)
	}
	if s := dig(out, "session", "m3"); s != round2(2*practical) {
		t.Errorf("%v of %v", s, practical)
	}
	more := out["more_ships"].(map[string]any)
	if more["practical_m3_per_hour"] != practical || more["ships_and_fits_cost"] != 2e7 || more["hours_to_pay_back"] == nil {
		t.Errorf("%v", more)
	}
	x := out["compared_fit"].(map[string]any)
	if dig(x, "fleet", "m3_per_hour") != 37260.0 || dig(x, "switching", "ships") != 2.0 || fmt.Sprint(dig(x, "switching", "without_price")) != "[Mystery]" {
		t.Errorf("%v", x)
	}
	if s := fmt.Sprint(out["what_limits_it"]); !strings.Contains(s, "skills: with all at 5") || !strings.Contains(s, "trips to unload") || strings.Contains(s, "nobody gives a boost") {
		t.Error(s)
	}
	if !strings.Contains(notes(out), "want only 100000") {
		t.Error(notes(out))
	}
}

// Compressed ore is not what is mined, however it is written.
func TestMiningFleet_CompressedName(t *testing.T) {
	c := miners(t)
	for _, name := range []string{"Veldspar", "Compressed Veldspar", "COMPRESSED VELDSPAR", "cOmpressed  veldspar"} {
		o := c.ok("plan_mining_fleet", map[string]any{"fit": "[Digger, x]\nLaser\n", "ore": name})["ore"].(map[string]any)
		if o["isk_per_m3_mined"] != 120.0 {
			t.Errorf("%s: %v", name, o)
		}
	}
	if _, e := c.call("plan_mining_fleet", map[string]any{"fit": "[Digger, x]\nLaser\n", "ore": "compressed compressed veldspar"}); !strings.Contains(e, "no ore") {
		t.Error(e)
	}
}

func TestMiningFleet_Pilots(t *testing.T) {
	c := miners(t)
	// Zed can't fly it, and Kim flies something else.
	out := c.ok("plan_mining_fleet", map[string]any{"fit": "[Digger, Hard]\nLaser\n", "second_fit": "[Digger, Better]\nLaser\n", "second_characters": "Kim"})
	m := list(out["miners"])
	if len(m) != 3 || m[1]["counted"] != false || fmt.Sprint(m[1]["problems"]) != "[needs Mining 2]" || m[2]["role"] != "second fit" || dig(out, "fleet", "m3_per_hour") != 7920+17160.0 {
		t.Errorf("%v", out)
	}
	if s := fmt.Sprint(out["what_limits_it"]); !strings.HasPrefix(s, "[Zed can't fly the fit") || !strings.Contains(s, "nobody gives a boost") || dig(out, "fleet", "isk_per_hour") != nil {
		t.Error(s)
	}
	out = c.ok("plan_mining_fleet", map[string]any{"fit": "[Digger, x]\nLaser\n", "all_skills_5": true, "pilots": 4, "active_percent": 50})
	if len(list(out["miners"])) != 4 || dig(out, "fleet", "m3_per_hour") != 4*12375.0 || dig(out, "fleet", "practical_m3_per_hour") != 2*12375.0 {
		t.Errorf("%v", out["fleet"])
	}
	// A booster that can't be fitted boosts nobody.
	out = c.ok("plan_mining_fleet", map[string]any{"fit": "[Digger, x]\nLaser\n", "booster_fit": "[Digger, Boss Overloaded]\nBurst\n", "booster": "Kim"})
	if m := list(out["miners"]); out["mining_cycle_change_percent"] != nil || m[2]["counted"] != false || m[1]["m3_per_hour"] != m[1]["m3_per_hour_without_boosts"] {
		t.Errorf("%v", out)
	}
	for says, args := range map[string]map[string]any{
		"fit is empty": {"fit": " "}, "1 to 100": {"fit": "[Digger, x]", "active_percent": 101}, "goes with": {"fit": "[Digger, x]", "booster": "Kim"},
		"no ore, ice or gas": {"fit": "[Digger, x]", "ore": "Cheese"}, "give pilots": {"fit": "[Digger, x]", "all_skills_5": true}, `gas called "Tritanium"`: {"fit": "[Digger, x]", "ore": "Tritanium"},
		"can't be both": {"fit": "[Digger, x]", "booster_fit": "[Digger, Boss]", "booster": "Kim", "second_fit": "[Digger, y]", "second_characters": "Kim"},
	} {
		if _, e := c.call("plan_mining_fleet", args); !strings.Contains(e, says) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

func TestRankSkills(t *testing.T) {
	c := miners(t)
	// Mining 2 and Cooking 1 are queued.
	must(t, c.st.ReplaceQueue(ctx, 1, []store.QueueEntry{{Position: 0, SkillID: miningSkill, FinishedLevel: 2}, {Position: 1, SkillID: 11, FinishedLevel: 1}}, t0))
	out := c.ok("rank_skills", map[string]any{"goal": "mining", "fit": "[Digger, x]\nLaser\n", "character": "Zed"})
	clean(t, out)
	if out["now"] != 7260.0 || out["after_the_queue"] != 7920.0 || fmt.Sprint(out["queued_without_effect"]) != "[Cooking 1]" {
		t.Errorf("%v", out)
	}
	s := list(out["skills"])
	if len(s) != 2 || s[0]["skill"] != "Mining" || s[0]["to_level"] != 3.0 || s[0]["change"] != 660.0 || s[0]["change_percent"] != 8.33 || s[0]["requires_first"] != nil {
		t.Fatalf("%v", s)
	}
	// Astrogeology takes Mining 4 first, which counts as well. So does Mass
	// Mining, but it adds nothing to that itself, so it is not there.
	if s[1]["skill"] != "Astrogeology" || fmt.Sprint(s[1]["requires_first"]) != "[Mining 3 Mining 4]" || s[1]["change"] != 1782.0 {
		t.Errorf("%v", s[1])
	}
	out = c.ok("rank_skills", map[string]any{"goal": "industry", "character": "Zed"})
	if s := list(out["skills"]); len(s) != 2 || s[0]["skill"] != "Industry" || s[1]["skill"] != "Mass Production" || !strings.Contains(s[1]["brings"].(string), "1 more manufacturing") || len(out["queued_without_effect"].([]any)) != 2 {
		t.Errorf("%v", out)
	}
	for says, args := range map[string]map[string]any{"goal is empty": {"goal": ""}, "give fit": {"goal": "mining", "character": "Zed"}, "goal must be": {"goal": "fun", "fit": "[Digger, x]", "character": "Zed"}} {
		if _, e := c.call("rank_skills", args); !strings.Contains(e, says) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// Seconds and percent are not mixed up when the queue makes a fit stable.
func TestRankSkills_CapacitorTurnsStable(t *testing.T) {
	c := miners(t)
	c.fits.answer = func(r dogma.Request) (dogma.Result, error) {
		out := dogma.Result{Ship: dogma.Part{TypeID: 1, Stats: map[string]float64{}}}
		if r.Skills[miningSkill] < 2 {
			out.Ship.Stats["capacitorDepletesIn"] = 120
		} else {
			out.Ship.Stats["capacitorDepletesIn"], out.Ship.Stats["capacitorStablePercentage"] = -1, 30
		}
		return out, nil
	}
	must(t, c.st.ReplaceQueue(ctx, 1, []store.QueueEntry{{SkillID: miningSkill, FinishedLevel: 2}}, t0))
	out := c.ok("rank_skills", map[string]any{"goal": "capacitor", "fit": "[Digger, x]\nLaser\n", "character": "Zed"})
	if out["now"] != 120.0 || out["now_stat"] != "cap_lasts_seconds" || out["after_the_queue"] != 30.0 || out["stat"] != "cap_stable_percent" {
		t.Errorf("%v", out)
	}
}

// The names of what bursts give are only right if the engine knows them.
func TestMiningFleet_RealEngine(t *testing.T) {
	c := miners(t)
	var d store.RefData
	for id, name := range map[int32]string{miningSkill: "Mining", 3410: "Astrogeology", 17940: "Mining Barge", 22551: "Exhumers", 22578: "Mining Upgrades", 22536: "Mining Foreman", 22552: "Mining Director",
		29637: "Industrial Command Ships", 3348: "Leadership", 3184: "ORE Industrial", 3385: "Reprocessing", 60377: "Simple Ore Processing", 3380: "Industry", 3402: "Science", 3327: "Spaceship Command", 32918: "Mining Frigate", 12195: "Shipyard"} {
		d.Types = append(d.Types, store.RefType{ID: id, Name: name, CategoryID: 16, Published: true})
		d.Skills = append(d.Skills, store.RefSkill{ID: id, PrimaryAttr: 166, SecondaryAttr: 165, Rank: 3})
	}
	must(t, c.ref.ReplaceRef(ctx, "real", d))
	realEngine(t, c)
	const hulk, orca = "[Hulk, x]\n\n\nModulated Strip Miner II, Veldspar Mining Crystal I\nModulated Strip Miner II, Veldspar Mining Crystal I\n", "[Orca, x]\n\n\nMining Foreman Burst II, Mining Laser Optimization Charge\n"
	out := c.ok("plan_mining_fleet", map[string]any{"fit": hulk, "booster_fit": orca, "all_skills_5": true, "pilots": 2})
	m := list(out["miners"])
	t.Log(m, out["mining_cycle_change_percent"])
	if b := out["mining_cycle_change_percent"].(float64); b > -15 || b < -50 {
		t.Errorf("burst %v", b)
	}
	if a, b := m[0]["m3_per_hour_without_boosts"].(float64), m[0]["m3_per_hour"].(float64); a < 20000 || b < a*1.15 {
		t.Errorf("%v, boosted %v", a, b)
	}
	began := time.Now()
	r := c.ok("rank_skills", map[string]any{"goal": "mining", "fit": hulk, "character": "Zed"})
	t.Log(time.Since(began), r["skills"])
	if len(list(r["skills"])) < 3 {
		t.Errorf("%v", r)
	}
}

func TestReviewAssets(t *testing.T) {
	c := traders(t)
	c.m.histories[forge][tritanium] = traded30(5, 1000)
	c.m.orders[forge][rifter] = append(c.m.orders[forge][rifter], buyAt(jitaStation, jitaID, 3.9e5, 2, market.RangeStation))
	c.owner(1, "Zed")
	c.doc(1, "wallet", 1e6)
	at := func(id int64, kind int32, n, where int64, flag string) esidata.Asset {
		return esidata.Asset{ItemID: id, TypeID: kind, Quantity: n, LocationID: where, LocationFlag: flag}
	}
	c.f.names[jitaStation] = store.Name{Name: "Jita IV - Moon 4", Category: "station", SystemID: jitaID}
	c.f.names[dodixieHub], c.f.names[market2] = store.Name{Name: "Dodixie IX", Category: "station"}, store.Name{Name: "Fricoure II", Category: "station"}
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{
		at(1, rifter, 1, jitaStation, "Hangar"), at(2, rifter, 1, jitaStation, "Hangar"), at(3, plate, 1, 2, "LoSlot0"), at(4, tritanium, 1e6, jitaStation, "Hangar"), at(5, plate, 1e6, jitaStation, "Hangar"),
		at(6, tritanium, 10, market2, "Hangar"), at(7, tritanium, 5, dodixieHub, "Hangar"), at(8, pyerite, 1e6, jitaStation, "Hangar")}})
	out := c.ok("review_assets", map[string]any{"keep": "pyer"})
	clean(t, out)
	s := list(out["could_be_sold"])
	if len(s) != 2 || s[0]["item"] != "Fernite Carbide Composite Armor Plate" || s[1]["item"] != "Tritanium" || s[1]["quantity"] != 1000015.0 || s[1]["days_to_sell"] != 10001.0 || !strings.HasPrefix(s[1]["advice"].(string), "hard to sell") {
		t.Errorf("%v", s)
	}
	if h := list(out["spare_ships"]); len(h) != 1 || h[0]["count"] != 2.0 || h[0]["without_modules"] != 1.0 {
		t.Errorf("%v", h)
	}
	// From Jita: Dodixie is next, then Fricoure.
	w := list(out["scattered"])
	if out["base"] != "Jita" || len(w) != 2 || w[0]["system"] != "Dodixie" || w[0]["jumps_from_last"] != 1.0 || w[1]["system"] != "Fricoure" || w[1]["jumps_from_last"] != 2.0 {
		t.Errorf("%v %v", out["base"], w)
	}
	if out["liquid_isk"] != 1e6 || out["liquid_percent"] == nil {
		t.Errorf("%v", out)
	}
	all := out["omitted"].(float64)
	if out := c.ok("review_assets", map[string]any{"keep": "e", "limit": 1}); len(list(out["scattered"])) != 1 || list(out["scattered"])[0]["system"] != "Dodixie" || out["omitted"] != all+1 {
		t.Errorf("%v", out)
	}
}

// One who pays less tax and another who pays less for orders are not one seller.
func TestTradeFees_OfOneSeller(t *testing.T) {
	c := characterSetup(t)
	seedChar(t, c.st, 1, "Zed", store.SkillRow{SkillID: industry.SkillAccounting, TrainedLevel: 5, ActiveLevel: 5})
	seedChar(t, c.st, 2, "Abe", store.SkillRow{SkillID: industry.SkillBrokerRelations, TrainedLevel: 5, ActiveLevel: 5})
	chars, err := c.st.ListCharacters(ctx)
	must(t, err)
	now, order, err := (&deps{st: c.st, ref: c.ref, esi: c.f, now: func() time.Time { return t0 }}).tradeFees(ctx, chars)
	if want := min(industry.SalesTax(5)+industry.BrokerFee(0), industry.SalesTax(0)+industry.BrokerFee(5)); err != nil || now != industry.SalesTax(5) || order != want {
		t.Errorf("%v %v %v, want %v", now, order, err, want)
	}
}

func TestShoppingList(t *testing.T) {
	c := traders(t)
	c.owner(1, "Zed")
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 2, TypeID: rifter, Quantity: 1, LocationID: stationID, LocationFlag: "Hangar"},
		{ItemID: 3, TypeID: plate, Quantity: 3, LocationID: 2, LocationFlag: "LoSlot0"}, {ItemID: 4, TypeID: tritanium, Quantity: 700, LocationID: stationID, LocationFlag: "Hangar"}}})
	out := c.ok("shopping_list", map[string]any{"items": "Rifter 2, Tritanium 300, Fernite Carbide Composite Armor Plate 1, Cheese", "times": 2})
	clean(t, out)
	l := list(out["items"])
	// 3 more Rifters at 400000; 2 plates at 2000, as those fitted don't count.
	if len(l) != 3 || l[0]["to_buy"] != 3.0 || l[0]["cost"] != 1.2e6 || l[1]["to_buy"] != 0.0 || l[2]["to_buy"] != 2.0 || l[2]["owned_fitted"] != 3.0 || out["total_cost"] != 1204000.0 || out["complete"] != false {
		t.Errorf("%v", out)
	}
	if out["multibuy"] != "Rifter 3\nFernite Carbide Composite Armor Plate 2" || fmt.Sprint(out["unknown_items"]) != "[Cheese]" {
		t.Errorf("%q", out["multibuy"])
	}
	if out = c.ok("shopping_list", map[string]any{"items": "Tritanium 700"}); out["complete"] != true || out["total_cost"] != 0.0 {
		t.Errorf("%v", out)
	}
}

func TestOpportunities(t *testing.T) {
	c := traders(t)
	c.synced(1, "wallet")
	c.doc(1, "wallet", 3e6)
	c.ok("set_goals", map[string]any{"reserve_isk": 1e6, "hours_per_week": 14, "home_system": "Jita"})
	c.i.threats = map[int64]intel.Threat{jitaID: threat(0, 0, 0), dodixieID: threat(5, 20, 60)}
	out := c.ok("find_opportunities", map[string]any{"trade_to": "Dodixie", "cargo_m3": 10000})
	clean(t, out)
	if out["budget"] != 2e6 || out["hours_per_day"] != 2.0 {
		t.Errorf("%v %v", out["budget"], out["hours_per_day"])
	}
	kinds := map[string]map[string]any{}
	for _, o := range list(out["results"]) {
		if kinds[o["kind"].(string)] == nil {
			kinds[o["kind"].(string)] = o
		}
	}
	// 4 Rifters fit the hold: 3 at 400000 and one at 500000.
	if x := kinds["trading"]; x == nil || x["risk"] != "high" || x["capital"].(float64) > 2e6 || !strings.Contains(x["details"].(string), "4 Rifter") || x["isk_per_hour_played"] == nil {
		t.Errorf("trading %v", x)
	}
	if x := kinds["manufacturing"]; x == nil || x["risk"] != "none" || x["what"] != "make Rifter" || fmt.Sprint(x["needs"]) != "[the blueprint: sold on the market]" {
		t.Errorf("manufacturing %v", x)
	}
	if l := list(c.ok("find_opportunities", map[string]any{"activities": "trading, Trading,trading", "trade_to": "Dodixie"})["results"]); len(l) != 1 {
		t.Errorf("looked more than once: %v", l)
	}
	if s := fmt.Sprint(out["not_looked_at"]); !strings.Contains(s, "mining: give mining_fit and ore") || !strings.Contains(s, "selling: ") {
		t.Error(s)
	}
	// Who accepts less risk sees it lower.
	score := func(tolerance string) float64 {
		out := c.ok("find_opportunities", map[string]any{"activities": "trading", "trade_to": "Dodixie", "risk_tolerance": tolerance})
		return list(out["results"])[0]["score"].(float64)
	}
	if low, high := score("low"), score("high"); low >= high {
		t.Errorf("low %v, high %v", low, high)
	}
	for says, args := range map[string]map[string]any{"activities must be": {"activities": "piracy"}, "sort_by must": {"sort_by": "luck"}, "at most 24": {"hours_per_day": 25}} {
		if _, e := c.call("find_opportunities", args); !strings.Contains(e, says) {
			t.Errorf("%v: %q", args, e)
		}
	}
}
