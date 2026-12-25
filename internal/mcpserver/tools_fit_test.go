package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// fakeFits is the fitting engine as the tool sees it.
type fakeFits struct {
	mu     sync.Mutex
	asked  []dogma.Request
	answer func(dogma.Request) (dogma.Result, error)
	types  []dogma.Type
}

func (f *fakeFits) Catalog(context.Context) ([]dogma.Type, error) { return f.types, nil }

func (f *fakeFits) Build() int32 { return 77 }

func (f *fakeFits) Check(_ context.Context, r dogma.Request) (dogma.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r)
	if f.answer == nil {
		return dogma.Result{Ship: dogma.Part{TypeID: rifter}}, nil
	}
	return f.answer(r)
}

const (
	rifterFit = "[Rifter, Test]\nLarge Remote Armor Repairer II\n"
	saved     = `[{"fitting_id":1,"name":"Digger","description":"","ship_type_id":587,"items":[{"flag":"HiSlot0","quantity":1,"type_id":26914}]}]`
)

func fitSetup(t *testing.T) (*caller, *fakeFits) {
	c := characterSetup(t)
	seedChar(t, c.st, 1, "Zed", store.SkillRow{SkillID: gunnery, TrainedLevel: 5, ActiveLevel: 4}, store.SkillRow{SkillID: smallHybrid, TrainedLevel: 1})
	c.put(1, "implants", `[9899]`)
	return c, c.fits
}

func result(stats map[string]float64, items ...dogma.Item) func(dogma.Request) (dogma.Result, error) {
	return func(dogma.Request) (dogma.Result, error) {
		return dogma.Result{Ship: dogma.Part{TypeID: rifter, Stats: stats}, Items: items}, nil
	}
}

func fits(out map[string]any) []map[string]any { return list(out["fits"]) }

func pilot(out map[string]any, fit int) map[string]any { return list(fits(out)[fit]["pilots"])[0] }

func TestCheckFit_Pasted(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = result(map[string]float64{"ehp": 3623.456, "maxVelocity": 1048.361, "capacitorDepletesIn": -1, "capacitorStablePercentage": 41}, dogma.Item{Part: dogma.Part{TypeID: ocular}, Slot: "implant", Quantity: 1})
	out := c.ok("check_fit", map[string]any{"fit": rifterFit})
	if len(f.asked) != 1 {
		t.Fatalf("asked %d times", len(f.asked))
	}
	r := f.asked[0]
	if r.Fit != rifterFit || fmt.Sprint(r.Skills) != "map[3300:4]" || !slices.Equal(r.Implants, []int32{ocular}) {
		t.Errorf("asked %+v", r)
	}
	fit, p := fits(out)[0], pilot(out, 0)
	if fit["name"] != "Test" || fit["ship"] != "Rifter" || p["character"] != "Zed" || p["works"] != true || fmt.Sprint(p["implants_counted"]) != "[Ocular Filter - Basic]" {
		t.Errorf("fit %v", fit)
	}
	if s := fmt.Sprint(p["stats"]); s != "map[cap_stable_percent:41 ehp:3623.46 speed_m_s:1048.36]" {
		t.Errorf("stats %s", s)
	}
	if out["ship_data_build"] != 77.0 || out["data_as_of"] != "2026-12-22T12:00:00Z" || !strings.Contains(fmt.Sprint(out["assumptions"]), "equal damage") {
		t.Errorf("out %v", out)
	}
	if strings.Contains(fmt.Sprint(out["assumptions"]), "mining") {
		t.Error("assumptions about mining without any")
	}
}

func TestCheckFit_CapRunsOut(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = result(map[string]float64{"capacitorDepletesIn": 95.5, "capacitorStablePercentage": 0})
	if s := fmt.Sprint(pilot(c.ok("check_fit", map[string]any{"fit": rifterFit}), 0)["stats"]); s != "map[cap_lasts_seconds:95.5]" {
		t.Errorf("stats %s", s)
	}
}

func TestCheckFit_Saved(t *testing.T) {
	c, f := fitSetup(t)
	seedChar(t, c.st, 2, "Amy")
	c.put(1, "fittings", saved)
	c.put(2, "fittings", saved) // the same one
	c.ok("check_fit", map[string]any{"fit": " digger ", "characters": "Amy"})
	if len(f.asked) != 1 || !strings.HasPrefix(f.asked[0].Fit, "[Rifter, Digger]\n") || !strings.Contains(f.asked[0].Fit, "Large Remote Armor Repairer II") {
		t.Errorf("asked %+v", f.asked)
	}
}

func TestCheckFit_SameNameTwice(t *testing.T) {
	c, f := fitSetup(t)
	seedChar(t, c.st, 2, "Amy")
	c.put(1, "fittings", saved)
	c.put(2, "fittings", strings.Replace(saved, "HiSlot0", "HiSlot1", 1)[:len(saved)-2]+`},{"fitting_id":2,"name":"Digger","description":"","ship_type_id":11987,"items":[]}]`)
	if _, e := c.call("check_fit", map[string]any{"fit": "Digger"}); !strings.Contains(e, "more than one saved fit") || len(f.asked) != 0 {
		t.Errorf("%q, asked %d", e, len(f.asked))
	}
}

func TestCheckFit_NotFound(t *testing.T) {
	c, _ := fitSetup(t)
	c.put(1, "fittings", saved)
	for _, args := range []map[string]any{{"fit": "Nope"}, {"fit": rifterFit, "compare_with": "Nope"}} {
		if _, e := c.call("check_fit", args); !strings.Contains(e, `"Nope"`) || !strings.Contains(e, "get_fittings") {
			t.Errorf("%v: %q", args, e)
		}
	}
	if _, e := c.call("check_fit", map[string]any{"fit": " "}); !strings.Contains(e, "fit is empty") {
		t.Errorf("empty: %q", e)
	}
}

func TestCheckFit_Mining(t *testing.T) {
	c, f := fitSetup(t)
	mines := func(amount, ms float64, n int64, active bool) dogma.Item {
		return dogma.Item{Part: dogma.Part{TypeID: remoteArmorII, Stats: map[string]float64{"miningAmount": amount, "duration": ms}}, Slot: "high", Quantity: n, Active: active}
	}
	f.answer = result(map[string]float64{"generalMiningHoldCapacity": 30000}, mines(352.253086, 45000, 1, true), mines(60, 60000, 2, true), mines(500, 1000, 1, false), mines(10, 0, 1, true))
	out := c.ok("check_fit", map[string]any{"fit": rifterFit})
	// 352.253086 / 45 s = 28180.25 an hour, and two drones with 3600 each.
	if s := fmt.Sprint(pilot(out, 0)["stats"]); s != "map[mining_hold_m3:30000 mining_m3_per_hour:35380.25 minutes_to_fill:50.88]" {
		t.Errorf("stats %s", s)
	}
	if !strings.Contains(fmt.Sprint(out["assumptions"]), "critical hits") {
		t.Errorf("assumptions %v", out["assumptions"])
	}
}

func TestCheckFit_NoCharge(t *testing.T) {
	c, f := fitSetup(t)
	gun := dogma.Item{Part: dogma.Part{TypeID: remoteArmorII}, Slot: "high", Quantity: 1, TakesCharge: true}
	loaded, cargo := gun, gun
	loaded.Charge, loaded.TypeID = 34, guardian
	cargo.Slot, cargo.TypeID = "cargo", gunnery
	f.answer = result(nil, gun, gun, loaded, cargo)
	if s := fmt.Sprint(fits(c.ok("check_fit", map[string]any{"fit": rifterFit}))[0]["without_charge"]); s != "[Large Remote Armor Repairer II]" {
		t.Errorf("without charge %s", s)
	}
}

func TestCheckFit_Problems(t *testing.T) {
	const item = "Large Remote Armor Repairer II"
	c, f := fitSetup(t)
	for rule, want := range map[string]string{
		`{"type":"resource","resource":"cpu","used":120,"available":100}`:         "needs 120 CPU, has 100",
		`{"type":"resource","resource":"drone_bay","used":10.004,"available":0}`:  "needs 10 m³ of drone bay, has 0",
		`{"type":"resource","resource":"new_thing","used":2,"available":1}`:       "needs 2 new thing, has 1",
		`{"type":"slots","slot":"high","used":4,"available":3}`:                   "has 4 modules for 3 high slots",
		`{"type":"slots","slot":"turret","used":4,"available":3}`:                 "has 4 modules for 3 turret hardpoints",
		`{"type":"wrong_slot","expected":"low"}`:                                  item + " belongs in a low slot",
		`{"type":"rig_size","ship":1,"item":2}`:                                   item + " is a rig of the wrong size for this ship",
		`{"type":"ship_restricted"}`:                                              item + " can't be fitted to this ship",
		`{"type":"max_group","group_id":9,"limit":"active","used":2,"allowed":1}`: "only 1 module of the kind of " + item + " may be active, this has 2",
		`{"type":"charge_size","module":1,"charge":2}`:                            "the charge in " + item + " has the wrong size",
		`{"type":"brand_new"}`:                                                    item + " breaks the rule brand new",
	} {
		var v dogma.Violation
		must(t, json.Unmarshal([]byte(`{"target":{"type":"item","index":0},"rule":`+rule+`}`), &v))
		f.answer = func(dogma.Request) (dogma.Result, error) {
			return dogma.Result{Ship: dogma.Part{TypeID: rifter}, Items: []dogma.Item{{Part: dogma.Part{TypeID: remoteArmorII}}}, Violations: []dogma.Violation{v, v}}, nil
		}
		p := pilot(c.ok("check_fit", map[string]any{"fit": rifterFit}), 0)
		if s := fmt.Sprint(p["problems"]); s != "["+want+"]" || p["works"] != false {
			t.Errorf("%s: %s, works %v", rule, s, p["works"])
		}
	}
}

func TestCheckFit_MissingSkills(t *testing.T) {
	c, f := fitSetup(t)
	var v []dogma.Violation
	must(t, json.Unmarshal([]byte(`[{"target":{"type":"item","index":0},"rule":{"type":"skill","type_id":3300,"required":4,"level":1}},
		{"target":{"type":"ship"},"rule":{"type":"skill","type_id":3300,"required":5,"level":1}},
		{"target":{"type":"ship"},"rule":{"type":"not_a_skill","type_id":5}}]`), &v))
	f.answer = func(dogma.Request) (dogma.Result, error) {
		return dogma.Result{Ship: dogma.Part{TypeID: rifter}, Items: []dogma.Item{{}}, Violations: v}, nil
	}
	p := pilot(c.ok("check_fit", map[string]any{"fit": rifterFit}), 0)
	if s := fmt.Sprint(p["missing_skills"], p["problems"], p["works"]); s != "[map[have:1 need:5 skill:Gunnery]] [] false" {
		t.Errorf("got %s", s)
	}
}

func TestCheckFit_Compare(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = func(r dogma.Request) (dogma.Result, error) {
		s := map[string]float64{"ehp": 1000, "maxVelocity": 300, "damageAlpha": 5}
		if strings.Contains(r.Fit, "Other") {
			s = map[string]float64{"ehp": 1200.5, "maxVelocity": 300, "capacity": 50}
		}
		return dogma.Result{Ship: dogma.Part{TypeID: rifter, Stats: s}}, nil
	}
	out := c.ok("check_fit", map[string]any{"fit": rifterFit, "compare_with": "[Rifter, Other]\n"})
	if len(fits(out)) != 2 || pilot(out, 0)["change_from_first"] != nil {
		t.Fatalf("fits %v", out["fits"])
	}
	if s := fmt.Sprint(pilot(out, 1)["change_from_first"]); s != "map[cargo_m3:50 ehp:200.5 volley:-5]" {
		t.Errorf("change %s", s)
	}
}

func TestCheckFit_AllSkillsV(t *testing.T) {
	c, f := fitSetup(t)
	out := c.ok("check_fit", map[string]any{"fit": rifterFit, "all_skills_5": true})
	if r := f.asked[0]; len(f.asked) != 1 || len(r.Skills) != 4 || r.Skills[gunnery] != 5 || r.Skills[logiCruisers] != 5 || len(r.Implants) != 0 {
		t.Errorf("asked %+v", f.asked)
	}
	if p := pilot(out, 0); p["character"] != "all skills at 5" || len(c.f.asked) != 0 {
		t.Errorf("pilot %v, EVE asked for %v", p, c.f.asked)
	}
}

func TestCheckFit_Limits(t *testing.T) {
	c, f := fitSetup(t)
	if _, e := c.call("check_fit", map[string]any{"fit": rifterFit + strings.Repeat("x", 8001-len(rifterFit))}); !strings.Contains(e, "too long") {
		t.Errorf("8001 bytes: %q", e)
	}
	for id := int64(2); id <= 11; id++ {
		seedChar(t, c.st, id, fmt.Sprint("Pilot ", id))
	}
	if _, e := c.call("check_fit", map[string]any{"fit": rifterFit}); !strings.Contains(e, "at most 10 characters") || len(f.asked) != 0 {
		t.Errorf("11 characters: %q", e)
	}
}

func TestCheckFit_NoData(t *testing.T) {
	c, f := fitSetup(t)
	const want = "ship data not loaded yet; try again in a few minutes"
	f.answer = func(dogma.Request) (dogma.Result, error) { return dogma.Result{}, dogma.ErrNoData }
	if _, e := c.call("check_fit", map[string]any{"fit": rifterFit}); e != want {
		t.Errorf("%q", e)
	}
	c.cs = connect(t, buildServer((&deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, now: func() time.Time { return t0 }}).tools(), perms.Options))
	if _, e := c.call("check_fit", map[string]any{"fit": rifterFit}); e != want {
		t.Errorf("without an engine: %q", e)
	}
}

func TestCheckFit_NeverSynced(t *testing.T) {
	c, f := fitSetup(t)
	must(t, c.st.UpsertCharacter(ctx, store.Character{ID: 2, Name: "New", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte("sealed"), AddedAt: t0}))
	seedChar(t, c.st, 3, "Plain") // no implants known
	out := c.ok("check_fit", map[string]any{"fit": rifterFit})
	if len(list(fits(out)[0]["pilots"])) != 2 || len(f.asked) != 2 {
		t.Errorf("pilots %v", fits(out)[0]["pilots"])
	}
	if n := notes(out); !strings.Contains(n, "New") || !strings.Contains(n, "Plain is calculated without implants") {
		t.Errorf("notes %s", n)
	}
}

func TestCheckFit_Sanitized(t *testing.T) {
	c, f := fitSetup(t)
	if n := fits(c.ok("check_fit", map[string]any{"fit": "[Rifter, Te\u200bst\u202e]\n"}))[0]["name"]; n != "Test" {
		t.Errorf("name %q", n)
	}
	f.answer = func(dogma.Request) (dogma.Result, error) {
		return dogma.Result{}, dogma.FitError("unknown type Ba\u200bd\u202e")
	}
	if _, e := c.call("check_fit", map[string]any{"fit": rifterFit}); e != "the fit can't be read: unknown type Bad" {
		t.Errorf("error %q", e)
	}
}

func TestCheckFit_CapKinds(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = func(r dogma.Request) (dogma.Result, error) {
		s := map[string]float64{"ehp": 1, "capacitorDepletesIn": -1, "capacitorStablePercentage": 41}
		if strings.Contains(r.Fit, "Other") {
			s = map[string]float64{"ehp": 2, "capacitorDepletesIn": 95}
		}
		return dogma.Result{Ship: dogma.Part{TypeID: rifter, Stats: s}}, nil
	}
	p := pilot(c.ok("check_fit", map[string]any{"fit": rifterFit, "compare_with": "[Rifter, Other]\n"}), 1)
	if s := fmt.Sprint(p["change_from_first"]); s != "map[ehp:1]" {
		t.Errorf("change %s", s)
	}
}

// Mining is with the mining drones out, damage with the others.
func TestCheckFit_MixedDrones(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = func(r dogma.Request) (dogma.Result, error) {
		mining := dogma.Item{Part: dogma.Part{TypeID: guardian, Stats: map[string]float64{mined: 10, cycle: 60000}}, Slot: "drone_bay", Quantity: 5, Active: r.MiningDrones, Idle: !r.MiningDrones}
		combat := dogma.Item{Part: dogma.Part{TypeID: rifter}, Slot: "drone_bay", Quantity: 5, Active: !r.MiningDrones, Idle: r.MiningDrones}
		dps := 100.0
		if r.MiningDrones {
			dps = 0
		}
		return dogma.Result{Ship: dogma.Part{TypeID: rifter, Stats: map[string]float64{"damagePerSecondWithoutReload": dps}}, Items: []dogma.Item{mining, combat}}, nil
	}
	out := c.ok("check_fit", map[string]any{"fit": rifterFit})
	if s := fmt.Sprint(pilot(out, 0)["stats"], pilot(out, 0)["not_running"]); s != "map[dps:100 mining_m3_per_hour:3000] <nil>" {
		t.Errorf("got %s", s)
	}
	if !strings.Contains(fmt.Sprint(out["assumptions"]), "not both at once") {
		t.Errorf("assumptions %v", out["assumptions"])
	}
}

func TestCheckFit_NotCounted(t *testing.T) {
	c, f := fitSetup(t)
	f.answer = func(dogma.Request) (dogma.Result, error) {
		idle := dogma.Item{Part: dogma.Part{TypeID: remoteArmorII}, Slot: "high", Quantity: 1, Idle: true}
		drones := dogma.Item{Part: dogma.Part{TypeID: guardian}, Slot: "drone_bay", Quantity: 3, Idle: true}
		mutated := dogma.Item{Part: dogma.Part{TypeID: remoteArmorII}, Slot: "medium", Quantity: 1, Active: true, NoRolls: true}
		return dogma.Result{Ship: dogma.Part{TypeID: rifter}, Items: []dogma.Item{idle, idle, drones, mutated}, Mode: guardian}, nil
	}
	out := c.ok("check_fit", map[string]any{"fit": rifterFit})
	p := pilot(out, 0)
	if s := fmt.Sprint(p["not_running"]); s != "[2 x Large Remote Armor Repairer II 3 x Guardian]" {
		t.Errorf("not running %s", s)
	}
	if s := fmt.Sprint(p["problems"]); p["works"] != false || s != "[Large Remote Armor Repairer II counts as nothing here, since the fit lacks its rolled values; the numbers are wrong without them]" {
		t.Errorf("problems %s", s)
	}
	if fits(out)[0]["mode"] != "Guardian" {
		t.Errorf("mode %v", fits(out)[0]["mode"])
	}
}

// realEngine makes the tool calculate for real.
func realEngine(t *testing.T, c *caller) {
	file := os.Getenv("DOGMA_TEST_DATA")
	if file == "" {
		t.Skip("DOGMA_TEST_DATA is not set to an sde.dat")
	}
	data, err := os.ReadFile(file)
	must(t, err)
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "sde.dat"), data, 0o600))
	engine, err := dogma.Open(ctx, dir)
	must(t, err)
	t.Cleanup(func() { _ = engine.Close() })
	c.cs = connect(t, buildServer((&deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, fits: engine, now: func() time.Time { return t0 }}).tools(), perms.Options))
}

// What people paste is not as tidy as what the game exports.
func TestCheckFit_Untidy(t *testing.T) {
	c, _ := fitSetup(t)
	realEngine(t, c)
	want := fmt.Sprint(pilot(c.ok("check_fit", map[string]any{"fit": "[Rifter, x]\nDamage Control II /offline\n\n1MN Afterburner II\n"}), 0)["stats"])
	for _, text := range []string{
		"[Rifter, x]\nDamage Control II /OFFLINE\n\n1MN Afterburner II\n",
		"\n [Rifter, x] \r\nDamage Control II /offline \r\n \r\n  1MN Afterburner II\t\r\n",
	} {
		if got := fmt.Sprint(pilot(c.ok("check_fit", map[string]any{"fit": text}), 0)["stats"]); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

// The fit's own implant goes before the character's in the same slot.
func TestCheckFit_ImplantsCounted(t *testing.T) {
	c, _ := fitSetup(t)
	realEngine(t, c)
	c.put(1, "implants", `[22534]`) // Highwall MX-1003
	const fit = "[Venture, x]\n\n\nMiner II\n\n\n\nInherent Implants 'Highwall' Mining MX-1005\n"
	for _, v := range []bool{false, true} {
		if s := fmt.Sprint(pilot(c.ok("check_fit", map[string]any{"fit": fit, "all_skills_5": v}), 0)["implants_counted"]); s != "[type 22535]" {
			t.Errorf("all skills %v: counted %s", v, s)
		}
	}
}

// The names of the stats are only right if the engine knows them.
func TestCheckFit_RealEngine(t *testing.T) {
	c, _ := fitSetup(t)
	realEngine(t, c)
	out := c.ok("check_fit", map[string]any{"fit": "[Venture, V]\nMining Laser Upgrade I\n\n1MN Afterburner I\n\nMiner II\nMiner II\n125mm Railgun I, Antimatter Charge S\n\nSmall Cargohold Optimization I\n\nMining Drone I x2\n",
		"compare_with": "[Venture, W]\n\n\nMiner II\n125mm Railgun I\n"})
	stats := pilot(out, 0)["stats"].(map[string]any)
	for _, k := range slices.Concat(slices.Collect(maps.Values(fitStats)), []string{minedHour, "minutes_to_fill"}) {
		if v, _ := stats[k].(float64); v <= 0 {
			t.Errorf("%s is %v", k, stats[k])
		}
	}
	if stats["cap_lasts_seconds"] == nil && stats["cap_stable_percent"] == nil {
		t.Errorf("nothing about the capacitor: %v", stats)
	}
	if s := fmt.Sprint(fits(out)[0]["without_charge"], fits(out)[1]["without_charge"]); !strings.HasPrefix(s, "<nil> [") {
		t.Errorf("without charge %s", s)
	}
	t.Log(out)
}

// A hauler's special holds are most of what it carries.
func TestCheckFit_Holds(t *testing.T) {
	c, _ := fitSetup(t)
	realEngine(t, c)
	for ship, want := range map[string]map[string]float64{
		"Miasmos": {"cargo_m3": 550, "mining_hold_m3": 42000},
		"Epithal": {"cargo_m3": 550, "planetary_hold_m3": 45000, "command_center_hold_m3": 6000},
		"Kryos":   {"cargo_m3": 550, "mineral_hold_m3": 50000, "ice_hold_m3": 30000},
	} {
		got := map[string]float64{}
		for k, v := range pilot(c.ok("check_fit", map[string]any{"fit": "[" + ship + ", x]\n"}), 0)["stats"].(map[string]any) {
			if strings.HasSuffix(k, "_m3") {
				got[k] = v.(float64)
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: %v, want %v", ship, got, want)
		}
	}
}

// As the game shows it for this fit.
func TestCheckFit_Slots(t *testing.T) {
	c, _ := fitSetup(t)
	realEngine(t, c)
	const fit = "[Miasmos, x]\nInertial Stabilizers II\nInertial Stabilizers II\nInertial Stabilizers II\nInertial Stabilizers II\n\n" +
		"10MN Afterburner II\nMedium Shield Extender I\nMedium Shield Extender I\nMedium Shield Extender I\n\n\n" +
		"[Empty Rig slot]\n[Empty Rig slot]\nMedium Low Friction Nozzle Joints II\n"
	slots := pilot(c.ok("check_fit", map[string]any{"fit": fit, "all_skills_5": true}), 0)["slots"].(map[string]any)
	for slot, want := range map[string]string{"low": "map[total:4 used:4]", "medium": "map[total:4 used:4]", "rig": "map[total:3 used:1]"} {
		if got := fmt.Sprint(slots[slot]); got != want {
			t.Errorf("%s is %s, want %s", slot, got, want)
		}
	}
	if slots["subsystem"] != nil {
		t.Errorf("slots %v", slots)
	}
	slots = pilot(c.ok("check_fit", map[string]any{"fit": "[Rifter, x]\n\n\n200mm AutoCannon I\nRocket Launcher I\n", "all_skills_5": true}), 0)["slots"].(map[string]any)
	for slot, used := range map[string]float64{"high": 2, "turret": 1, "launcher": 1} {
		if s, _ := slots[slot].(map[string]any); s["used"] != used || s["total"].(float64) < used {
			t.Errorf("%s is %v", slot, s)
		}
	}
}
