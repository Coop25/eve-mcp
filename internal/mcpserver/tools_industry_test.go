package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// industryToolNames are the tools of tools_industry.go that TestPublic_ToolSet expects.
var industryToolNames = []string{"get_industry_jobs", "get_blueprints", "get_planets", "get_mining", "blueprint_profits", "build_plan", "find_manufacturing", "find_industry_facilities"}

// industryCalls are calls that work, for TestIsolation_Tools.
var industryCalls = map[string]map[string]any{
	"get_industry_jobs": {}, "get_blueprints": {}, "get_planets": {}, "get_mining": {},
	"blueprint_profits": {"items": "Rifter"}, "build_plan": {"item": "Rifter"}, "find_manufacturing": {},
}

const (
	pyerite   = 35
	rifterBP  = 691
	wolf      = 11371
	wolfBP    = 11372
	plate     = 11545
	plateBP   = 11546
	carbide   = 16670
	carbideBP = 46204
	gas       = 16634
	shipSkill = 3395 // advanced small ship construction
	container = 3297
	veldspar  = 1230
	launchpad = 2544
	control   = 2848
	refinery  = 2473
	metals    = 2267
	bacteria  = 2393
	aqua      = 2268
	planetID  = 40009082
)

func item(id int32, name string, volume float64) store.RefType {
	return store.RefType{ID: id, Name: name, Published: true, Volume: volume * 10, PackagedVolume: volume}
}

// factory is a caller with a character 1, Zed, who has everything industrial.
func factory(t *testing.T) *caller {
	c := setup(t)
	makes := func(id int32, activity string, seconds int64, product int32, n int64, materials map[int32]int64, skills map[int32]int) store.RefBlueprint {
		return store.RefBlueprint{ID: id, Activity: activity, Seconds: seconds, Materials: materials, Skills: skills, Products: []store.RefProduct{{TypeID: product, Quantity: n, Probability: 1}}}
	}
	pad, unset := item(launchpad, "Barren Launchpad", 0), item(refinery, "Barren Basic Industry Facility", 0)
	pad.Capacity, unset.GroupID = 10000, groupProcessors
	raw := item(metals, "Base\u200b Metals", .001)
	must(t, c.ref.ReplaceRef(ctx, "b1", store.RefData{
		Types: []store.RefType{item(tritanium, "Tritanium", .01), item(pyerite, "Pyerite", .01), item(rifter, "Rifter", 2500), item(rifterBP, "Rifter Blueprint", .01),
			item(wolf, "Wolf", 2500), item(wolfBP, "Wolf Blueprint", .01), item(plate, "Fernite Carbide Composite Armor Plate", 1), item(plateBP, "Fernite Plate Blueprint", .01),
			item(carbide, "Fernite Carbide", .01), item(carbideBP, "Fernite Carbide Reaction Formula", .01), item(gas, "Atmospheric Gases", .05), item(container, "Small Standard Container", 10),
			item(veldspar, "Veldspar", .01), pad, unset, raw, item(bacteria, "Bacteria", .038), item(aqua, "Aqueous Liquids", .001), item(control, "Barren Extractor Control Unit", 0),
			item(industry.SkillIndustry, "Industry", .01), item(shipSkill, "Advanced Small Ship Construction", .01)},
		Skills: []store.RefSkill{{ID: industry.SkillIndustry, Rank: 1}, {ID: shipSkill, Rank: 8, JobTimeBonus: -1}},
		Blueprints: []store.RefBlueprint{
			makes(rifterBP, store.Manufacturing, 6000, rifter, 1, map[int32]int64{tritanium: 32000, pyerite: 6000}, map[int32]int{industry.SkillIndustry: 1}),
			{ID: rifterBP, Activity: "invention", Products: []store.RefProduct{{TypeID: wolfBP, Quantity: 1, Probability: .3}}},
			makes(wolfBP, store.Manufacturing, 100000, wolf, 1, map[int32]int64{rifter: 1, plate: 75}, map[int32]int{industry.SkillIndustry: 5, shipSkill: 1}),
			makes(plateBP, store.Manufacturing, 1000, plate, 10, map[int32]int64{carbide: 44}, map[int32]int{industry.SkillIndustry: 1}),
			makes(carbideBP, store.Reaction, 10800, carbide, 10000, map[int32]int64{gas: 100}, map[int32]int{industry.SkillReactions: 1}),
		},
		Schematics: []store.RefSchematic{{ID: 131, Name: "Bacteria", Seconds: 1800, Inputs: map[int32]int64{metals: 3000}, Outputs: map[int32]int64{bacteria: 20}}},
		Systems:    []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9}, {ID: perimeter, Name: "Perimeter", Security: .9}},
		Planets:    []store.RefPlanet{{ID: planetID, SystemID: jitaID, Number: 4}},
	}))
	c.m.averages = map[int32]float64{tritanium: 4, pyerite: 10, rifter: 5e5, wolf: 3e7, plate: 2000, carbide: 30, gas: 20, veldspar: 15}
	c.m.adjusted = map[int32]float64{tritanium: 4, pyerite: 10, rifter: 4e5, plate: 1000, carbide: 25, gas: 10}
	c.m.jita = map[int32]market.Quote{tritanium: {Buy: 3, Sell: 5}, pyerite: {Buy: 8, Sell: 10}, rifter: {Buy: 4e5, Sell: 6e5}, wolf: {Buy: 2e7, Sell: 3e7},
		plate: {Buy: 1000, Sell: 2000}, carbide: {Buy: 20, Sell: 30}, gas: {Buy: 10, Sell: 20}}
	c.m.indices = map[int64]market.CostIndex{jitaID: {Manufacturing: .05, Reaction: .02}, perimeter: {Manufacturing: .01}}
	c.f.names = map[int64]store.Name{stationID: {Name: "Jita IV - Moon 4", Category: "station"}, citadel: {Name: "Bad\u202e Yard", Category: "structure", SystemID: perimeter},
		jitaID: {Name: "Jita", Category: "solar_system"}, perimeter: {Name: "Perimeter", Category: "solar_system"}}
	c.maker(1, "Zed", store.SkillRow{SkillID: industry.SkillIndustry, ActiveLevel: 5}, store.SkillRow{SkillID: industry.SkillAdvancedIndustry, ActiveLevel: 5},
		store.SkillRow{SkillID: skillMassProduction, ActiveLevel: 5, TrainedLevel: 5}, store.SkillRow{SkillID: skillAdvancedMassProduction, ActiveLevel: 2, TrainedLevel: 4},
		store.SkillRow{SkillID: skillLaboratory, ActiveLevel: 3}, store.SkillRow{SkillID: skillColonies, ActiveLevel: 4},
		store.SkillRow{SkillID: industry.SkillAccounting, ActiveLevel: 5}, store.SkillRow{SkillID: industry.SkillBrokerRelations, ActiveLevel: 5})
	return c
}

// maker adds a character of which everything industrial was synced at t0.
func (c *caller) maker(id int64, name string, skills ...store.SkillRow) {
	c.t.Helper()
	seedChar(c.t, c.st, id, name, skills...)
	for _, ep := range syncer.Endpoints {
		if ep.Group == syncer.GroupIndustry || ep.Name == "assets" {
			must(c.t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: ep.Name, LastOK: t0}))
		}
	}
}

func (c *caller) record(char int64, kind string, id int64, at time.Time, v any) {
	c.t.Helper()
	b, err := json.Marshal(v)
	must(c.t, err)
	_, err = c.st.PutRecords(ctx, char, "", kind, []store.Record{{ID: id, At: at, Body: b}})
	must(c.t, err)
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		v = v.(map[string]any)[k]
	}
	return v
}

func TestGetIndustryJobs(t *testing.T) {
	c := factory(t)
	job := func(id int64, activity int, status string, end time.Duration) esidata.IndustryJob {
		return esidata.IndustryJob{ID: id, ActivityID: activity, BlueprintTypeID: rifterBP, ProductTypeID: rifter, FacilityID: citadel, Runs: 10, Status: status, Cost: 1000, EndDate: t0.Add(end)}
	}
	done := t0.Add(-24 * time.Hour)
	none := int64(0)
	old := job(6, 8, "delivered", -30*time.Hour)
	old.CompletedDate, old.SuccessfulRuns, old.Probability = &done, &none, .3
	c.doc(1, "industry_jobs", []esidata.IndustryJob{job(1, 1, "active", 5*time.Hour), job(2, 1, "active", 2*time.Hour), job(3, 1, "active", -time.Hour), job(4, 5, "paused", time.Hour), job(5, 9, "ready", -time.Hour), old})
	c.record(1, "industry_jobs", 6, done, old)
	c.record(1, "industry_jobs", 7, t0.AddDate(0, 0, -20), job(7, 1, "delivered", -480*time.Hour))
	out := c.ok("get_industry_jobs", nil)
	run, ready, recent := list(out["running"]), list(out["ready_to_deliver"]), list(out["recently_finished"])
	if len(run) != 3 || run[0]["status"] != "paused" || run[0]["activity"] != "copying" || run[1]["remaining"] != "2h" || run[1]["ends"] != "2026-12-22T14:00:00Z" || run[1]["location"] != "Bad Yard" || run[1]["product"] != "Rifter" {
		t.Errorf("running %v", run)
	}
	if len(ready) != 2 || ready[0]["status"] != "ready" || ready[1]["status"] != "ready" {
		t.Errorf("ready %v", ready)
	}
	if len(recent) != 1 || recent[0]["finished"] != "2026-12-21T12:00:00Z" || recent[0]["successful_runs"] != 0.0 || recent[0]["chance"] != .3 {
		t.Errorf("recent %v", recent)
	}
	s := list(out["slots"])
	if len(s) != 1 || dig(s[0], "manufacturing", "used") != 3.0 || dig(s[0], "manufacturing", "total") != 8.0 || dig(s[0], "science", "used") != 1.0 || dig(s[0], "science", "total") != 4.0 ||
		dig(s[0], "reactions", "used") != 1.0 || dig(s[0], "reactions", "total") != 1.0 {
		t.Errorf("slots %v", s)
	}
	out = c.ok("get_industry_jobs", map[string]any{"days": 30, "limit": 1})
	if len(list(out["recently_finished"])) != 1 || out["recent_omitted"] != 1.0 || out["running_omitted"] != 2.0 {
		t.Errorf("%v", out)
	}
}

func TestGetBlueprints(t *testing.T) {
	c := factory(t)
	print := func(id int64, typeID int32, location int64, flag string, quantity, runs int64, me, te int) esidata.Blueprint {
		return esidata.Blueprint{ItemID: id, TypeID: typeID, LocationID: location, LocationFlag: flag, Quantity: quantity, Runs: runs, MaterialEfficiency: me, TimeEfficiency: te}
	}
	const box, lost = citadel + 100, citadel + 200
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: box, TypeID: container, LocationID: citadel, LocationFlag: "Hangar", Singleton: true}}})
	c.doc(1, "blueprints", []esidata.Blueprint{print(1, rifterBP, stationID, "Hangar", -1, -1, 10, 20), print(2, wolfBP, box, "Unlocked", -2, 3, 2, 4), print(3, wolfBP, box, "Unlocked", -2, 3, 2, 4),
		print(4, wolfBP, lost, "Unlocked", -2, 1, 2, 4), print(5, plateBP, stationID, "Hangar", 5, -1, 0, 0)})
	out := c.ok("get_blueprints", nil)
	b := list(out["blueprints"])
	if out["originals"] != 6.0 || out["copies"] != 3.0 || len(b) != 4 {
		t.Fatalf("%v", out)
	}
	if b[0]["count"] != 5.0 || b[1]["blueprint"] != "Rifter Blueprint" || b[1]["kind"] != "original" || b[1]["me"] != 10.0 || b[1]["te"] != 20.0 || b[1]["runs"] != nil || b[1]["location"] != "Jita IV - Moon 4" {
		t.Errorf("originals %v", b[:2])
	}
	if b[2]["count"] != 2.0 || b[2]["runs"] != 3.0 || b[2]["location"] != "Bad Yard" || b[2]["container"] != "Small Standard Container" || b[3]["location"] != "unknown place" {
		t.Errorf("copies %v", b[2:])
	}
	for _, args := range []map[string]any{{"filter": "yard"}, {"filter": "WOLF", "limit": 1}, {"kind": "copy", "filter": "yard"}} {
		if l := list(c.ok("get_blueprints", args)["blueprints"]); len(l) != 1 || l[0]["blueprint"] != "Wolf Blueprint" {
			t.Errorf("%v: %v", args, l)
		}
	}
	if _, e := c.call("get_blueprints", map[string]any{"kind": "stolen"}); !strings.Contains(e, "original or copy") {
		t.Error(e)
	}
}

func TestGetPlanets(t *testing.T) {
	c := factory(t)
	at := func(h int) *time.Time { v := t0.Add(time.Duration(h) * time.Hour); return &v }
	ecu := func(product int32, ends *time.Time) string {
		b, _ := json.Marshal(ends)
		return fmt.Sprintf(`{"pin_id":1,"type_id":%d,"expiry_time":%s,"extractor_details":{"product_type_id":%d}}`, control, b, product)
	}
	busy, idle := at(-3).Format(time.RFC3339), at(-9).Format(time.RFC3339)
	colony := func(planet int64, pins ...string) string {
		return fmt.Sprintf(`{"planet_id":%d,"planet_type":"barren","solar_system_id":%d,"upgrade_level":4,"last_update":"%s","layout":{"pins":[%s]}}`, planet, jitaID, at(-3).Format(time.RFC3339), strings.Join(pins, ","))
	}
	mill := func(start string) string {
		return fmt.Sprintf(`{"pin_id":3,"type_id":%d,"schematic_id":131,"last_cycle_start":"%s"}`, refinery, start)
	}
	c.doc(1, "planets", json.RawMessage("["+
		colony(planetID+1, ecu(aqua, at(50)))+","+
		colony(planetID+2, ecu(aqua, at(40)))+","+
		colony(planetID, ecu(metals, at(-1)), ecu(metals, at(30)), mill(busy), mill(busy), mill(idle), fmt.Sprintf(`{"pin_id":9,"type_id":%d}`, refinery),
			fmt.Sprintf(`{"pin_id":4,"type_id":%d,"contents":[{"type_id":%d,"amount":10000},{"type_id":%d,"amount":24000}]}`, launchpad, metals, bacteria))+","+
		fmt.Sprintf(`{"planet_id":5,"planet_type":"gas","solar_system_id":%d,"upgrade_level":1,"last_update":"%s"}`, jitaID, busy)+"]"))
	out := c.ok("get_planets", nil)
	l := list(out["colonies"])
	if len(l) != 4 {
		t.Fatalf("%v", out)
	}
	p := l[0]
	if p["planet"] != "Jita IV" || p["next_expiry"] != "2026-12-23T18:00:00Z" || p["command_center_level"] != 4.0 || p["last_visit"] != "2026-12-22T09:00:00Z" {
		t.Errorf("%v", p)
	}
	// 10000 x 0.01 m3 + 24000 x 0.38 m3 of 10000 m3
	if s := list(p["storage"]); len(s) != 1 || s[0]["fill_percent"] != 92.0 || list(s[0]["contents"])[0]["item"] != "Bacteria" {
		t.Errorf("storage %v", s)
	}
	if f := list(p["factories"]); len(f) != 1 || f[0]["count"] != 3.0 || f[0]["idle_at_last_visit"] != 1.0 {
		t.Errorf("factories %v", f)
	}
	// Three factories, 20 each half hour. The metals are used up.
	if m := list(p["products"]); len(m) != 1 || m[0]["item"] != "Bacteria" || m[0]["per_hour"] != 120.0 {
		t.Errorf("products %v", m)
	}
	if a := p["attention"].([]any); len(a) != 4 || !strings.HasPrefix(a[0].(string), "1 extractors stand still") {
		t.Errorf("attention %v", a)
	}
	if e := list(p["extractors"]); e[0]["expired"] != true || e[1]["expired"] != false || e[0]["product"] != "Base Metals" {
		t.Errorf("extractors %v", e)
	}
	if l[1]["planet"] != "planet 5" || l[2]["next_expiry"] != "2026-12-24T04:00:00Z" || len(l[2]["attention"].([]any)) != 0 || list(l[2]["products"])[0]["item"] != "Aqueous Liquids" {
		t.Errorf("the rest %v", l[1:])
	}
	if s := list(out["slots"]); s[0]["used"] != 4.0 || s[0]["total"] != 5.0 {
		t.Errorf("slots %v", s)
	}
	if l := list(c.ok("get_planets", map[string]any{"filter": "bacteria"})["colonies"]); len(l) != 1 {
		t.Errorf("filtered %v", l)
	}
}

func TestGetMining(t *testing.T) {
	c := factory(t)
	c.maker(2, "Abe")
	mined := func(char, id int64, day int, ore int32, system, n int64) {
		at := t0.Truncate(24*time.Hour).AddDate(0, 0, -day)
		c.record(char, "mining", id, at, esidata.Mined{Date: at.Format(time.DateOnly), SystemID: system, TypeID: ore, Quantity: n})
	}
	mined(1, 1, 0, veldspar, jitaID, 1000)
	mined(1, 2, 6, veldspar, perimeter, 500)
	mined(1, 3, 7, veldspar, perimeter, 9999)
	mined(2, 4, 0, gas, jitaID, 10)
	out := c.ok("get_mining", map[string]any{"days": 7})
	if dig(out, "total", "quantity") != 1510.0 || dig(out, "total", "value") != 1500*15.0+200 || dig(out, "total", "volume_m3") != 1500*.1+10*.5 {
		t.Errorf("total %v", out["total"])
	}
	ore, day, who := list(out["by_ore"]), list(out["by_day"]), list(out["by_character"])
	if len(ore) != 2 || ore[0]["name"] != "Veldspar" || ore[0]["quantity"] != 1500.0 || len(day) != 2 || day[0]["name"] != "2026-12-22" || day[0]["quantity"] != 1010.0 || len(who) != 2 || who[1]["name"] != "Abe" {
		t.Errorf("%v", out)
	}
	if out := c.ok("get_mining", map[string]any{"filter": "perim", "characters": "Zed"}); dig(out, "total", "quantity") != 10499.0 || len(list(out["by_system"])) != 1 {
		t.Errorf("filtered %v", out)
	}
	if out := c.ok("get_mining", map[string]any{"limit": 1}); out["omitted"] != 5.0 {
		t.Errorf("omitted %v", out["omitted"])
	}
}

func row(l []map[string]any, item string) map[string]any {
	if i := slices.IndexFunc(l, func(r map[string]any) bool { return r["item"] == item }); i >= 0 {
		return l[i]
	}
	return nil
}

// ownRifter is an original of ME 10 and TE 20.
var ownRifter = esidata.Blueprint{ItemID: 1, TypeID: rifterBP, LocationID: stationID, LocationFlag: "Hangar", Quantity: -1, Runs: -1, MaterialEfficiency: 10, TimeEfficiency: 20}

// All numbers here are worked out by hand from the prices in factory.
func TestBlueprintProfits(t *testing.T) {
	c := factory(t)
	worse := ownRifter
	worse.MaterialEfficiency = 5
	c.doc(1, "blueprints", []esidata.Blueprint{worse, ownRifter, {ItemID: 2, TypeID: wolfBP, LocationID: stationID, LocationFlag: "Hangar", Quantity: -2, Runs: 2, MaterialEfficiency: 2, TimeEfficiency: 4}})
	out := c.ok("blueprint_profits", nil)
	l := list(out["results"])
	if len(l) != 2 || l[0]["item"] != "Wolf" {
		t.Fatalf("%v", out)
	}
	r := row(l, "Rifter")
	// 288000 x 5 + 54000 x 10. Value 188000 a run, of which 5 + 0.25 + 4 %. Fees 3.375 + 1.5 % of 6 million.
	for k, want := range map[string]any{"owner": "Zed", "kind": "original", "me": 10.0, "runs": 10.0, "materials_cost": 1980000.0, "job_cost": 173900.0, "revenue": 6e6, "fees": 292500.0,
		"profit": 3553600.0, "margin_percent": 165.0, "time": "9h 4m", "isk_per_hour": 391941.18} { // 10 x 6000 s x .8 x .8 x .85
		if r[k] != want {
			t.Errorf("Rifter %s: %v, want %v", k, r[k], want)
		}
	}
	w := l[0]
	// The copy has 2 runs: 2 Rifters, 147 plates.
	if w["runs"] != 2.0 || w["kind"] != "copy" || w["materials_cost"] != 2*6e5+147*2000.0 || !slices.Equal(w["missing_skills"].([]any), []any{"Advanced Small Ship Construction 1"}) {
		t.Errorf("Wolf %v", w)
	}
	if a := fmt.Sprint(out["assumptions"]); !strings.Contains(a, "Jita") || !strings.Contains(a, "sales tax 3.375%") || !strings.Contains(a, "SCC surcharge 4%") {
		t.Errorf("assumptions %v", a)
	}

	// The same in a Raitaru with a rig, elsewhere, bought and sold the other way round.
	r = list(c.ok("blueprint_profits", map[string]any{"items": "rifter blueprint", "runs": 10, "facility": "Raitaru", "rig_material_percent": 2, "rig_time_percent": 20, "system": "perimeter",
		"facility_tax_percent": 1, "materials_at": "buy", "product_at": "buy", "sales_tax_percent": 5, "broker_fee_percent": 1})["results"])[0]
	// 279418 x 3.03 + 52391 x 8.08; 1880000 x (.0097 + .01 + .04)
	if r["materials_cost"] != 1269955.82 || r["job_cost"] != 112236.0 || r["revenue"] != 4e6 || r["fees"] != 2e5 || r["time"] != "6h 10m" {
		t.Errorf("elsewhere %v", r)
	}
}

func TestBlueprintProfits_NamedAndSorted(t *testing.T) {
	c := factory(t)
	delete(c.m.jita, carbide)
	out := c.ok("blueprint_profits", map[string]any{"items": "Rifter, Wolf\nFernite Carbide,Nonsense\u202e,Tritanium", "sort_by": "isk_per_hour", "limit": 1})
	l := list(out["results"])
	if len(l) != 1 || out["omitted"] != 1.0 || !slices.Equal(out["without_price"].([]any), []any{"Fernite Carbide"}) {
		t.Fatalf("%v", out)
	}
	if l[0]["item"] != "Wolf" || l[0]["me"] != 2.0 || l[0]["te"] != 4.0 || l[0]["owner"] != nil {
		t.Errorf("nobody's blueprint: %v", l[0])
	}
	if n := fmt.Sprint(out["notes"]); !strings.Contains(n, `unknown item "Nonsense"`) || !strings.Contains(n, "Tritanium cannot be manufactured") {
		t.Errorf("notes %v", n)
	}
	for _, args := range []map[string]any{{"sort_by": "luck"}, {"system": "Nowhere"}, {"facility": "shed"}, {"rig_material_percent": 2}, {"materials_at": "steal"}, {"sales_tax_percent": -1}, {"runs": -1}} {
		if _, e := c.call("blueprint_profits", args); e == "" || strings.Contains(e, "internal error") {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// Prices are asked for one by one, so for no more than 100 items.
func TestBlueprintProfits_FewQuestions(t *testing.T) {
	c := factory(t)
	var d store.RefData
	var own []esidata.Blueprint
	c.m.averages, c.m.jita = map[int32]float64{}, map[int32]market.Quote{}
	for i := range int32(80) {
		bp, product, material := 1000+i, 2000+i, 3000+i
		d.Types = append(d.Types, item(product, fmt.Sprintf("Thing %d", i), 1))
		d.Blueprints = append(d.Blueprints, store.RefBlueprint{ID: bp, Activity: store.Manufacturing, Seconds: 60, Materials: map[int32]int64{material: 1}, Products: []store.RefProduct{{TypeID: product, Quantity: 1}}})
		own = append(own, esidata.Blueprint{TypeID: bp, Quantity: -1})
		c.m.averages[product], c.m.averages[material] = float64(100*i), 1
		c.m.jita[product], c.m.jita[material] = market.Quote{Sell: float64(100 * i)}, market.Quote{Sell: 1}
	}
	d.Systems = []store.RefSystem{{ID: jitaID, Name: "Jita"}}
	must(t, c.ref.ReplaceRef(ctx, "b2", d))
	c.doc(1, "blueprints", own)
	out := c.ok("blueprint_profits", map[string]any{"limit": 100})
	if l := list(out["results"]); len(l) != 50 || l[0]["item"] != "Thing 79" || l[49]["item"] != "Thing 30" || out["not_compared"] != 30.0 {
		t.Errorf("%d results, %v", len(l), out["not_compared"])
	}
}

func TestBuildPlan_BuyingComponents(t *testing.T) {
	c := factory(t)
	c.maker(2, "Abe", store.SkillRow{SkillID: industry.SkillIndustry, ActiveLevel: 3})
	c.doc(1, "blueprints", []esidata.Blueprint{ownRifter})
	yes, no := true, false
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{
		{ItemID: 1, TypeID: tritanium, Quantity: 8000, LocationID: stationID, LocationFlag: "Hangar"}, {ItemID: 2, TypeID: tritanium, Quantity: 5, LocationID: 2004, LocationFlag: "AssetSafety"},
		{ItemID: 3, TypeID: pyerite, Quantity: 1000, LocationID: 99, LocationFlag: "Cargo", BlueprintCopy: &no}, {ItemID: 4, TypeID: pyerite, Quantity: 7, LocationID: 99, BlueprintCopy: &yes},
	}})
	out := c.ok("build_plan", map[string]any{"item": "rifter", "quantity": 10})
	// 288000 and 54000 less what is there.
	shop, stock := list(out["shopping_list"]), list(out["from_stock"])
	if len(shop) != 2 || shop[0]["item"] != "Tritanium" || shop[0]["quantity"] != 280000.0 || shop[0]["total"] != 1.4e6 || shop[0]["volume_m3"] != 2800.0 || shop[1]["quantity"] != 53000.0 {
		t.Errorf("shopping %v", shop)
	}
	if len(stock) != 2 || row(stock, "Tritanium")["quantity"] != 8000.0 || row(stock, "Pyerite")["quantity"] != 1000.0 {
		t.Errorf("stock %v", stock)
	}
	for k, want := range map[string]any{"to_buy": 1930000.0, "from_stock": 50000.0, "job_costs": 173900.0, "cost": 2153900.0, "cost_each": 215390.0, "product_value": 5707500.0, "profit": 3553600.0} {
		if got := dig(out, "sums", k); got != want {
			t.Errorf("%s: %v, want %v", k, got, want)
		}
	}
	if out["time_for"] != "Zed" || out["job_time"] != "9h 4m" || out["shortest_time"] != "9h 4m" || out["quantity"] != 10.0 {
		t.Errorf("%v", out)
	}
	// Without anything there, and with a blueprint of one's own choice.
	out = c.ok("build_plan", map[string]any{"item": "rifter", "ignore_stock": true, "me": 0, "te": 0})
	if j := list(out["jobs"])[0]; j["me"] != 0.0 || j["blueprint"] != "assumed as given" || j["owner"] != nil || row(list(out["shopping_list"]), "Tritanium")["quantity"] != 32000.0 || len(list(out["from_stock"])) != 0 {
		t.Errorf("%v", out)
	}
}

func TestBuildPlan_Depth(t *testing.T) {
	c := factory(t)
	c.maker(2, "Abe", store.SkillRow{SkillID: industry.SkillIndustry, ActiveLevel: 3})
	wolves := esidata.Blueprint{TypeID: wolfBP, Quantity: -2, Runs: 2, MaterialEfficiency: 2, TimeEfficiency: 4}
	c.doc(1, "blueprints", []esidata.Blueprint{ownRifter, wolves})
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{TypeID: rifter, Quantity: 1, LocationID: stationID, LocationFlag: "Hangar"}, {TypeID: rifter, Quantity: 1, LocationID: stationID, LocationFlag: "Hangar", Singleton: true}}})
	out := c.ok("build_plan", map[string]any{"item": "Wolf", "quantity": 3})
	// Two jobs, of 2 and 1 runs: 147 + 74 plates. One Rifter is there; the assembled one stays.
	if s := list(out["shopping_list"]); row(s, "Fernite Carbide Composite Armor Plate")["quantity"] != 221.0 || row(s, "Rifter")["quantity"] != 2.0 || row(s, "Rifter")["can_be_built"] != true {
		t.Errorf("%v", s)
	}
	if j := list(out["jobs"]); len(j) != 1 || j[0]["jobs"] != 2.0 || !strings.Contains(fmt.Sprint(out["notes"]), "do not have enough runs for 1") {
		t.Errorf("%v %v", j, out["notes"])
	}

	out = c.ok("build_plan", map[string]any{"item": "Wolf", "quantity": 3, "depth": 5})
	j, s := list(out["jobs"]), list(out["shopping_list"])
	// 221 plates are 23 runs of 10, of a blueprint nobody has: 23 x 44 carbide, to buy without reactions.
	p := row(j, "Fernite Carbide Composite Armor Plate")
	if len(j) != 3 || j[0]["item"] != "Wolf" || p["runs"] != 23.0 || p["spare"] != 9.0 || p["blueprint"] != "none owned" || row(j, "Rifter")["runs"] != 2.0 || row(j, "Rifter")["owner"] != "Zed" {
		t.Errorf("jobs %v", j)
	}
	if len(s) != 3 || row(s, "Fernite Carbide")["quantity"] != 1012.0 || row(s, "Tritanium")["quantity"] != 57600.0 {
		t.Errorf("shopping %v", s)
	}
	m := list(out["missing_skills"])
	if len(m) != 2 || m[0]["character"] != "Abe" || len(list(m[0]["missing"])) != 2 || len(list(m[1]["missing"])) != 1 || list(m[0]["missing"])[0]["have"] != 3.0 && list(m[0]["missing"])[1]["have"] != 3.0 {
		t.Errorf("missing %v", m)
	}

	out = c.ok("build_plan", map[string]any{"item": "Wolf", "quantity": 3, "depth": 5, "reactions": true, "facility": "tatara"})
	r := row(list(out["jobs"]), "Fernite Carbide")
	// One reaction of 10800 s, a quarter less; value 1000, of which 2 + 0.25 + 4 %.
	if r["activity"] != "reaction" || r["runs"] != 1.0 || r["spare"] != 8988.0 || r["time"] != "2h 15m" || r["job_cost"] != 63.0 || row(list(out["shopping_list"]), "Atmospheric Gases")["quantity"] != 100.0 {
		t.Errorf("reaction %v, %v", r, out["shopping_list"])
	}
}

func TestBuildPlan_BadQuestions(t *testing.T) {
	c := factory(t)
	for want, args := range map[string]map[string]any{`unknown item "Nope"`: {"item": "Nope\u202e"}, "cannot be manufactured": {"item": "Tritanium"}, "quantity": {"item": "Rifter", "quantity": -1},
		"depth": {"item": "Rifter", "depth": 11}, "me must": {"item": "Rifter", "me": 11}} {
		if _, e := c.call("build_plan", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
	must(t, c.ref.ReplaceRefData(ctx, "", nil, nil))
	for _, tool := range []string{"build_plan", "blueprint_profits"} {
		if _, e := c.call(tool, industryCalls[tool]); !strings.Contains(e, "not loaded yet") {
			t.Errorf("%s: %q", tool, e)
		}
	}
}

// A character that nothing is known about spoils nothing for the others.
func TestIndustryTools_NothingSynced(t *testing.T) {
	c := factory(t)
	seedChar(t, c.st, 2, "Ann\u202ea") // no permissions
	for name, args := range industryCalls {
		out := c.ok(name, args)
		b, _ := json.Marshal(out)
		if !strings.Contains(string(b), "Anna has to be authorized again") || strings.Contains(string(b), "\u202e") || out["data_as_of"] != "2026-12-22T12:00:00Z" {
			t.Errorf("%s: %s", name, b)
		}
	}
}
