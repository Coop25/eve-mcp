package mcpserver

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/dogma"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

const lowID = 100 // the first of the low modules the fake engine knows

// moduleSetup is a ship with 3 low slots, 1 used, and 1000 EHP. effect changes
// the result with a module added.
func moduleSetup(t *testing.T, types []dogma.Type, effect func(id int32, r *dogma.Result)) (*caller, *fakeFits) {
	c, f := fitSetup(t)
	f.types = types
	f.answer = func(q dogma.Request) (dogma.Result, error) {
		r := dogma.Result{Ship: dogma.Part{TypeID: rifter, Stats: map[string]float64{
			"ehp": 1000, "capacity": 100, "generalMiningHoldCapacity": 500, "cpuOutput": 200, "cpuLoad": 50, "powerOutput": 80, "powerLoad": 20,
			"lowSlots": 3, "hiSlots": 2, "medSlots": 2}}}
		r.Items = append(r.Items, dogma.Item{Part: dogma.Part{TypeID: lowID}, Slot: "low", Quantity: 1})
		if q.Try != nil {
			if q.Try.Replace == lowID {
				r.Items = nil
			} else if q.Try.Replace != 0 {
				return r, dogma.FitError("what is to be replaced is not in the fit")
			}
			for _, v := range types {
				if v.ID == q.Try.TypeID {
					r.Items = append(r.Items, dogma.Item{Part: dogma.Part{TypeID: v.ID}, Slot: v.Slot, Charge: q.Try.Charge, Quantity: 1, Active: true})
					effect(v.ID, &r)
				}
			}
		}
		return r, nil
	}
	return c, f
}

func low(id int32, name string) dogma.Type {
	return dogma.Type{ID: id, Name: name, Group: "Armor Plate", Category: dogma.CategoryModule, Slot: "low", Tier: "Tech I"}
}

func breaks(r *dogma.Result, kind string, more func(*dogma.Violation)) {
	var v dogma.Violation
	v.Target.Type, v.Target.Index, v.Rule.Type = "item", len(r.Items)-1, kind
	if more != nil {
		more(&v)
	}
	r.Violations = append(r.Violations, v)
}

func names(out map[string]any, key string) (all []string) {
	for _, m := range list(out[key]) {
		all = append(all, m["name"].(string))
	}
	return all
}

func (c *caller) fails(tool string, args map[string]any) string {
	c.t.Helper()
	out, e := c.call(tool, args)
	if e == "" {
		c.t.Fatalf("%s %v worked: %v", tool, args, out)
	}
	return e
}

func ask(more map[string]any) map[string]any {
	in := map[string]any{"fit": rifterFit, "kind": "armor plate", "goal": "tank"}
	for k, v := range more {
		in[k] = v
	}
	return in
}

func TestFindModules_Input(t *testing.T) {
	c, _ := moduleSetup(t, []dogma.Type{low(lowID, "Plate A"), low(101, "Plate B")}, func(int32, *dogma.Result) {})
	seedChar(t, c.st, 2, "Abe")
	for _, x := range []struct {
		in   map[string]any
		says string
	}{
		{map[string]any{"fit": " "}, "fit"},
		{map[string]any{"kind": " "}, "kind"},
		{map[string]any{"goal": " "}, "goal"},
		{map[string]any{"resource": "salt"}, "resource"},
		{map[string]any{}, "name one character"},
		{map[string]any{"character": "Zed", "replace": "Nonsense"}, "replace"},
		{map[string]any{"character": "Zed", "charge": "Plate A"}, "charge"},
		{map[string]any{"character": "Zed", "replace": "Plate B"}, "Plate B"},
	} {
		if s := c.fails("find_modules", ask(x.in)); !strings.Contains(s, x.says) {
			t.Errorf("%v: %s", x.in, s)
		}
	}
	if out := c.ok("find_modules", ask(map[string]any{"character": "zed"})); out["character"] != "Zed" {
		t.Errorf("character %v", out["character"])
	}
	if out := c.ok("find_modules", ask(map[string]any{"all_skills_5": true})); out["character"] != allSkills {
		t.Errorf("character %v", out["character"])
	}
}

func TestFindModules_NoSlot(t *testing.T) {
	c, f := moduleSetup(t, []dogma.Type{low(101, "Plate B")}, func(int32, *dogma.Result) {})
	f.answer = result(map[string]float64{"lowSlots": 1, "ehp": 5}, dogma.Item{Slot: "low", Quantity: 1})
	if s := c.fails("find_modules", ask(nil)); !strings.Contains(s, "replace") || len(f.asked) != 1 {
		t.Errorf("asked %d: %s", len(f.asked), s)
	}
}

func TestFindModules_OtherRack(t *testing.T) {
	high := dogma.Type{ID: 300, Name: "Armor Plate Gun", Group: "Gun", Slot: "high"}
	c, f := moduleSetup(t, []dogma.Type{low(lowID, "Plate A"), low(101, "Plate B"), high}, func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"] = 2000 })
	out := c.ok("find_modules", ask(map[string]any{"replace": "plate a"}))
	if n := names(out, "modules"); fmt.Sprint(n) != "[Plate A Plate B]" || fmt.Sprint(out["left_out"]) != "map[no_free_slot:1]" {
		t.Errorf("%v, left out %v", n, out["left_out"])
	}
	for _, q := range f.asked {
		if q.Try != nil && q.Try.TypeID == high.ID {
			t.Error("tried what belongs elsewhere")
		}
	}
}

func TestFindModules_Resources(t *testing.T) {
	miner := func(id int32, name string, skill int32) dogma.Type {
		return dogma.Type{ID: id, Name: name, Group: "Strip Miner", Slot: "high", Mines: true, Skills: []int32{skill}}
	}
	mines := func(id int32, r *dogma.Result) {
		r.Items[len(r.Items)-1].Stats = map[string]float64{mined: float64(id), cycle: 1000}
	}
	c, f := moduleSetup(t, []dogma.Type{miner(301, "Ore One", 3386), miner(302, "Ice One", iceHarvesting)}, mines)
	in := ask(map[string]any{"kind": "strip miner", "goal": "mining"})
	if s := c.fails("find_modules", in); !strings.Contains(s, "ice, ore") {
		t.Errorf("says %s", s)
	}
	in["resource"] = "Ore"
	if out := c.ok("find_modules", in); fmt.Sprint(names(out, "modules")) != "[Ore One]" || fmt.Sprint(out["left_out"]) != "map[other_resource:1]" {
		t.Errorf("got %v", out)
	}
	// What the fit mines already can't be added to it.
	plain := f.answer
	f.answer = func(q dogma.Request) (dogma.Result, error) {
		r, err := plain(q)
		r.Items = append(r.Items, dogma.Item{Part: dogma.Part{TypeID: 302, Stats: map[string]float64{mined: 1, cycle: 1}}, Slot: "high", Quantity: 1, Active: true})
		return r, err
	}
	if s := c.fails("find_modules", in); !strings.Contains(s, "mines ice") {
		t.Errorf("says %s", s)
	}
}

func TestFindModules_LeftOut(t *testing.T) {
	types := []dogma.Type{}
	for i := range 18 {
		types = append(types, low(int32(101+i), fmt.Sprintf("Plate %02d", i)))
	}
	c, _ := moduleSetup(t, types, func(id int32, r *dogma.Result) {
		r.Ship.Stats["ehp"] = 1000 + float64(id)
		skill := func(v *dogma.Violation) { v.Rule.TypeID, v.Rule.Required = smallHybrid, 3 }
		switch id - 101 {
		case 14:
			r.Ship.Stats["ehp"] = 9000
			breaks(r, "skill", skill)
		case 15:
			r.Ship.Stats["ehp"] = 1001
			breaks(r, "skill", skill)
		case 16:
			r.Ship.Stats["ehp"] = 9999
			breaks(r, "resource", func(v *dogma.Violation) { v.Target.Type, v.Rule.Resource, v.Rule.Used = "ship", "cpu", 5 })
		case 17:
			r.Ship.Stats["ehp"] = 1000
		}
	})
	out := c.ok("find_modules", ask(nil))
	got := names(out, "modules")
	if len(got) != 10 || got[0] != "Plate 13" || got[9] != "Plate 04" {
		t.Errorf("modules %v", got)
	}
	if s := fmt.Sprint(out["left_out"]); s != "map[does_not_fit:1 more_training:2 no_gain:1 not_shown:4]" {
		t.Errorf("left out %s", s)
	}
	need := list(out["better_with_more_skills"])
	if len(need) != 1 || need[0]["name"] != "Plate 14" || fmt.Sprint(need[0]["missing_skills"]) != "[map[have:0 need:3 skill:Small Hybrid Turret]]" {
		t.Errorf("with more skills %v", need)
	}
	best := list(out["modules"])[0]
	if best["result"] != 1114.0 || best["result_is"] != "ehp" || fmt.Sprint(best["change"]) != "map[ehp:114]" || best["cpu_left"] != 150.0 || best["powergrid_left"] != 60.0 || best["slot"] != "low" || best["tier"] != "Tech I" {
		t.Errorf("best %v", best)
	}
	if fmt.Sprint(out["slots_before"].(map[string]any)["low"]) != "map[total:3 used:1]" || out["stats_before"].(map[string]any)["ehp"] != 1000.0 {
		t.Errorf("before %v %v", out["slots_before"], out["stats_before"])
	}
}

func TestFindModules_NothingHelps(t *testing.T) {
	c, _ := moduleSetup(t, []dogma.Type{low(101, "Plate B")}, func(int32, *dogma.Result) {})
	out := c.ok("find_modules", ask(map[string]any{"goal": "mining_hold_m3"}))
	if len(list(out["modules"])) != 0 || !strings.Contains(notes(out), "mining_hold_m3") {
		t.Errorf("got %v", out)
	}
}

func TestFindModules_Groups(t *testing.T) {
	c, f := moduleSetup(t, []dogma.Type{low(101, "Plate B")}, func(int32, *dogma.Result) {})
	out := c.ok("find_modules", ask(map[string]any{"kind": "xyz"}))
	if fmt.Sprint(out["groups"]) != "[Armor Plate]" || len(f.asked) != 0 {
		t.Errorf("asked %d: %v", len(f.asked), out)
	}
}

func TestTryAll_TooSlow(t *testing.T) {
	tried := 0
	err := tryAll(ctx, time.Millisecond, 9, func(ctx context.Context, _ int) error {
		tried++
		time.Sleep(5 * time.Millisecond)
		return ctx.Err() // a calculation that began is never cut off
	})
	var ue userError
	if !errorsAs(err, &ue) || !strings.Contains(err.Error(), "narrower") || tried != 1 {
		t.Errorf("tried %d: %v", tried, err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := tryAll(gone, time.Second, 9, func(context.Context, int) error { return nil }); err != context.Canceled {
		t.Errorf("cancelled: %v", err)
	}
}

func TestFindModules_Charges(t *testing.T) {
	charge := func(id, group int32, name string, damage float64) dogma.Type {
		return dogma.Type{ID: id, Name: name, GroupID: group, Category: dogma.CategoryCharge, Tier: "Tech I", Damage: damage}
	}
	high := func(id, group int32, name string, mines bool) dogma.Type {
		return dogma.Type{ID: id, Name: name, Group: "Thing", Slot: "high", Charges: []int32{group}, Mines: mines}
	}
	c, _ := moduleSetup(t, []dogma.Type{high(301, 1, "Gun", false), high(302, 2, "Laser", true), high(303, 3, "Booster", false),
		charge(401, 1, "Weak", 5), charge(402, 1, "Strong", 9), charge(403, 2, "Crystal", 0)}, func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	charges := func(out map[string]any) string {
		m := map[string]any{}
		for _, v := range list(out["modules"]) {
			m[v["name"].(string)] = v["charge"]
		}
		return fmt.Sprint(m)
	}
	out := c.ok("find_modules", ask(map[string]any{"kind": "thing"}))
	if s := charges(out); s != "map[Booster:<nil> Gun:Strong Laser:<nil>]" {
		t.Errorf("charges %s", s)
	}
	if s := fmt.Sprint(out["assumptions"]); !strings.Contains(s, "empty: Booster") || !strings.Contains(s, "without a crystal") {
		t.Errorf("assumptions %s", s)
	}
	if s := charges(c.ok("find_modules", ask(map[string]any{"kind": "laser", "charge": "crystal"}))); s != "map[Laser:Crystal]" {
		t.Errorf("charges %s", s)
	}
}

func TestFindModules_Sanitized(t *testing.T) {
	c, _ := moduleSetup(t, []dogma.Type{low(101, "Plate\u202e B")}, func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	if n := names(c.ok("find_modules", ask(nil)), "modules"); fmt.Sprint(n) != "[Plate B]" {
		t.Errorf("%q", n)
	}
}

const stripFit = "[Retriever, x]\nMining Laser Upgrade II\n\nStrip Miner I\nStrip Miner I\n"

func realModules(t *testing.T) *caller {
	c, _ := fitSetup(t)
	var skills []store.RefSkill
	for id := int32(3300); id < 3460; id++ { // the engine ignores what is no skill
		skills = append(skills, store.RefSkill{ID: id})
	}
	for _, id := range []int32{3184, 12093, 33091, 33092, 33093, 33094, 33095, 33096, 33097, 33098, 20209, 20210, 20211, 20212, 20213, 11207, 12095, 12096, 12179, 12180, 12181, 12189, 16281, 17940, 22541, 22551, 22578, 24241, 24613, 25544, 25719, 26252, 26253, 26254, 26255, 26256, 26257, 26258, 26259, 26260, 26261, 32918, 33078, 33699} {
		skills = append(skills, store.RefSkill{ID: id})
	}
	must(t, c.ref.ReplaceRefData(ctx, "b2", []store.RefType{{ID: rifter, Name: "Rifter"}}, skills))
	realEngine(t, c)
	return c
}

func five(fit, kind, goal string, more ...string) map[string]any {
	in := map[string]any{"fit": fit, "kind": kind, "goal": goal, "all_skills_5": true}
	for i := 0; i+1 < len(more); i += 2 {
		in[more[i]] = more[i+1]
	}
	return in
}

func TestFindModules_Retriever(t *testing.T) {
	c := realModules(t)
	got := list(c.ok("find_modules", five(stripFit, "mining upgrade", "mining"))["modules"])
	for i, want := range []struct {
		name string
		hour float64
	}{{"Filmir’s Modified", 57395}, {"'Aoede'", 56878}, {"", 56360}, {"", 56360}} {
		if i >= len(got) || !strings.Contains(got[i]["name"].(string), want.name) || math.Abs(got[i]["result"].(float64)-want.hour) > 1 {
			t.Fatalf("place %d: %v", i, got)
		}
	}
	if n := fmt.Sprint(got[2]["name"], got[3]["name"]); !strings.Contains(n, "'Carpo'") || !strings.Contains(n, "Mining Laser Upgrade II") {
		t.Errorf("third and fourth are %s", n)
	}
}

// EVE writes this name with a curly apostrophe, people don't.
func TestFindModules_Apostrophe(t *testing.T) {
	c := realModules(t)
	if n := names(c.ok("find_modules", five(stripFit, "filmir's modified mining", "mining")), "modules"); len(n) != 1 {
		t.Errorf("by kind %v", n)
	}
	fit := strings.Replace(stripFit, "Mining Laser Upgrade II", "Filmir's Modified Mining Laser Upgrade", 1)
	if n := names(c.ok("find_modules", five(fit, "mining upgrade", "mining", "replace", "Filmir's Modified Mining Laser Upgrade")), "modules"); len(n) < 5 {
		t.Errorf("replaced %v", n)
	}
}

func TestFindModules_NoCapitals(t *testing.T) {
	c := realModules(t)
	out := c.ok("find_modules", five("[Retriever, draft]", "armor plate", "tank"))
	if n := names(out, "modules"); len(n) == 0 || strings.Contains(fmt.Sprint(n), "25000mm") || out["left_out"].(map[string]any)["does_not_fit"] == nil {
		t.Errorf("%v, left out %v", n, out["left_out"])
	}
}

func TestFindModules_MiasmosHold(t *testing.T) {
	c := realModules(t)
	out := c.ok("find_modules", five("[Miasmos, draft]", "cargo", "mining_hold_m3"))
	if n := names(out, "modules"); len(n) != 0 || !strings.Contains(notes(out), "mining_hold_m3") {
		t.Errorf("%v, notes %s", n, notes(out))
	}
	if n := names(c.ok("find_modules", five("[Miasmos, draft]", "cargo", "cargo_m3")), "modules"); !slices.Contains(n, "Expanded Cargohold II") {
		t.Errorf("for the cargo %v", n)
	}
}

func TestFindModules_Replace(t *testing.T) {
	c := realModules(t)
	change := map[string]any{}
	for _, m := range list(c.ok("find_modules", five(stripFit, "mining upgrade", "mining", "replace", "Mining Laser Upgrade II"))["modules"]) {
		change[m["name"].(string)] = m["change"].(map[string]any)[minedHour]
	}
	if v, ok := change["Mining Laser Upgrade II"]; !ok || v != nil {
		t.Errorf("itself: %v", change)
	}
	if v, _ := change["Elara Restrained Mining Laser Upgrade"].(float64); v >= 0 {
		t.Errorf("Elara: %v", change)
	}
}

func TestFindModules_Drones(t *testing.T) {
	c := realModules(t)
	got := list(c.ok("find_modules", five("[Vexor, draft]", "hobgoblin", "damage"))["modules"])
	if len(got) == 0 || got[0]["quantity"] != 5.0 || got[0]["slot"] != "drone_bay" {
		t.Errorf("got %v", got)
	}
	// Three heavy ones fill the bandwidth of 75.
	if got := list(c.ok("find_modules", five("[Vexor, draft]", "ogre", "damage"))["modules"]); len(got) == 0 || got[0]["quantity"] != 3.0 {
		t.Errorf("heavy: %v", got)
	}
	if s := c.fails("find_modules", five("[Rifter, draft]", "hobgoblin", "damage")); !strings.Contains(s, "drone bay") {
		t.Errorf("says %s", s)
	}
}

func plates(n int) (types []dogma.Type) {
	for i := range n {
		types = append(types, low(int32(101+i), fmt.Sprintf("Plate %02d", i)))
	}
	return types
}

func TestFindModules_MaxPrice(t *testing.T) {
	c, f := moduleSetup(t, plates(3), func(id int32, r *dogma.Result) { r.Ship.Stats["ehp"] += float64(id) })
	c.m.averages = map[int32]float64{101: 900000, 102: 2000000}
	out := c.ok("find_modules", ask(map[string]any{"max_price": 1000000}))
	if n := names(out, "modules"); fmt.Sprint(n) != "[Plate 02 Plate 00]" || fmt.Sprint(out["left_out"]) != "map[too_expensive:1]" || !strings.Contains(notes(out), "contract") {
		t.Errorf("%v, left out %v, notes %s", n, out["left_out"], notes(out))
	}
	if m := list(out["modules"]); m[0]["price"] != nil || m[1]["price"] != 900000.0 || m[1]["price_from"] != "EVE average" {
		t.Errorf("prices %v", m)
	}
	for _, q := range f.asked {
		if q.Try != nil && q.Try.TypeID == 102 {
			t.Error("tried what is too expensive")
		}
	}
	if s := c.fails("find_modules", ask(map[string]any{"max_price": -1})); !strings.Contains(s, "max_price") {
		t.Errorf("says %s", s)
	}
}

func TestFindModules_EqualByPrice(t *testing.T) {
	c, _ := moduleSetup(t, plates(3), func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	c.m.averages = map[int32]float64{102: 500, 103: 100}
	if n := names(c.ok("find_modules", ask(nil)), "modules"); fmt.Sprint(n) != "[Plate 02 Plate 01 Plate 00]" {
		t.Errorf("order %v", n)
	}
}

func TestFindModules_JitaOnlyShown(t *testing.T) {
	c, _ := moduleSetup(t, plates(20), func(id int32, r *dogma.Result) {
		r.Ship.Stats["ehp"] += float64(id)
		if id > 115 {
			breaks(r, "skill", func(v *dogma.Violation) { v.Rule.TypeID, v.Rule.Required = smallHybrid, 3 })
		}
	})
	c.m.jita = map[int32]market.Quote{115: {Buy: 5, Sell: 7}, 114: {Buy: 5}, 120: {Sell: 9}}
	c.m.averages = map[int32]float64{114: 6, 115: 1}
	out := c.ok("find_modules", ask(nil))
	if len(c.m.jitaAsked) != 1 || len(c.m.jitaAsked[0]) != 13 {
		t.Errorf("asked %v", c.m.jitaAsked)
	}
	m := list(out["modules"])
	if m[0]["price"] != 7.0 || m[0]["price_from"] != "Jita sell" || m[1]["price"] != 6.0 || m[1]["price_from"] != "EVE average" || list(out["better_with_more_skills"])[0]["price"] != 9.0 {
		t.Errorf("prices %v", out)
	}
}

func TestFindModules_NoPrices(t *testing.T) {
	c, _ := moduleSetup(t, plates(1), func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	c.m.averages, c.m.jitaErr = map[int32]float64{101: 5}, context.DeadlineExceeded
	if m := list(c.ok("find_modules", ask(nil))["modules"])[0]; m["price"] != 5.0 || m["price_from"] != "EVE average" {
		t.Errorf("got %v", m)
	}
	c.m.averages, c.m.averagesErr = nil, context.DeadlineExceeded
	out := c.ok("find_modules", ask(nil))
	if m := list(out["modules"]); len(m) != 1 || m[0]["price"] != nil || !strings.Contains(notes(out), "prices") {
		t.Errorf("got %v", out)
	}
	if s := c.fails("find_modules", ask(map[string]any{"max_price": 5})); !strings.Contains(s, "max_price") {
		t.Errorf("says %s", s)
	}
}

func module(t *testing.T, out map[string]any, name string) map[string]any {
	t.Helper()
	for _, m := range list(out["modules"]) {
		if m["name"] == name {
			return m
		}
	}
	t.Fatalf("no %s in %v, left out %v", name, names(out, "modules"), out["left_out"])
	return nil
}

func changeOf(m map[string]any, stat string) float64 {
	v, _ := m["change"].(map[string]any)[stat].(float64)
	return v
}

// All Tech I missiles of a size do the same damage; the ship makes the difference.
func TestFindModules_AmmunitionForTheShip(t *testing.T) {
	c := realModules(t)
	for _, x := range [][4]string{{"Drake", "heavy missile launcher ii", "Heavy Missile Launcher II", "Scourge Heavy Missile"}, {"Purifier", "torpedo launcher ii", "Torpedo Launcher II", "Mjolnir Torpedo"}} {
		if m := module(t, c.ok("find_modules", five("["+x[0]+", draft]", x[1], "damage")), x[2]); m["charge"] != x[3] {
			t.Errorf("%s: %v", x[0], m)
		}
	}
}

func TestFindModules_CapacitorBooster(t *testing.T) {
	c := realModules(t)
	const fit = "[Vexor, x]\nMedium Armor Repairer II\n\n50MN Microwarpdrive II\n"
	out := c.ok("find_modules", five(fit, "medium capacitor booster", "capacitor"))
	if s := fmt.Sprint(out["assumptions"]); !strings.Contains(s, "empty: ") || !strings.Contains(s, "Medium Capacitor Booster II") {
		t.Errorf("assumptions %s", s)
	}
	if n := names(c.ok("find_modules", five(fit, "medium capacitor booster", "capacitor", "charge", "Cap Booster 800")), "modules"); !slices.Contains(n, "Medium Capacitor Booster II") {
		t.Errorf("loaded %v", n)
	}
}

func TestFindModules_ReplaceLoaded(t *testing.T) {
	c := realModules(t)
	const gun = "Heavy Neutron Blaster II"
	out := c.ok("find_modules", five("[Vexor, x]\n\n\n"+gun+", Caldari Navy Antimatter Charge M\n", "heavy neutron blaster", "damage", "replace", gun))
	if m := module(t, out, gun); m["charge"] != "Caldari Navy Antimatter Charge M" || changeOf(m, "dps") != 0 {
		t.Errorf("itself %v", m)
	}
	if m := module(t, out, "Gara's Modified Heavy Neutron Blaster"); changeOf(m, "dps") <= 0 {
		t.Errorf("better one %v", m)
	}

	// A saved fit has no ammunition: its gun counts with some, not as nothing.
	out = c.ok("find_modules", five("[Vexor, x]\n\n\n"+gun+"\n", "heavy electron blaster", "damage", "replace", gun))
	if m := module(t, out, "Heavy Electron Blaster I"); changeOf(m, "dps") >= 0 || !strings.Contains(notes(out), gun+" with Antimatter Charge M") {
		t.Errorf("worse one %v, notes %s", m, notes(out))
	}

	const miner = "Modulated Strip Miner II"
	out = c.ok("find_modules", five("[Retriever, x]\n\n\n"+miner+", Simple Asteroid Mining Crystal Type A II\n", "strip miner", "mining", "replace", miner, "resource", "ore"))
	if m := module(t, out, miner); m["charge"] != "Simple Asteroid Mining Crystal Type A II" || changeOf(m, minedHour) != 0 {
		t.Errorf("miner %v", m)
	}
}

func TestFindModules_CapacitorRunsOut(t *testing.T) {
	c := realModules(t)
	runsOut := 0
	for _, m := range list(c.ok("find_modules", five("[Vexor, draft]", "50mn microwarpdrive", "speed"))["modules"]) {
		now, _ := m["capacitor_now"].(string)
		if changeOf(m, "cap_stable_percent") == 0 && now == "" {
			t.Errorf("nothing about the capacitor: %v", m)
		}
		if strings.HasPrefix(now, "lasts ") {
			runsOut++
		}
	}
	if runsOut == 0 {
		t.Error("none makes it run out, so nothing is tested")
	}
}

// An Assault Damage Control protects for 10 seconds, then not for minutes.
func TestFindModules_ShortEffect(t *testing.T) {
	c := realModules(t)
	out := c.ok("find_modules", five("[Ishtar, draft]", "damage control", "tank"))
	if n := names(out, "modules"); len(n) == 0 || strings.Contains(n[0], "Assault") {
		t.Errorf("order %v", n)
	}
	if s := fmt.Sprint(out["assumptions"]); !strings.Contains(s, "Assault Damage Control II") {
		t.Errorf("assumptions %s", s)
	}
	fit := c.ok("check_fit", map[string]any{"fit": "[Ishtar, x]\nAssault Damage Control II\n", "all_skills_5": true})
	if s := fmt.Sprint(fit["assumptions"]); !strings.Contains(s, "only works for 10") {
		t.Errorf("check_fit assumes %s", s)
	}
}

func TestFindModules_SkillsNamed(t *testing.T) {
	c, _ := moduleSetup(t, []dogma.Type{low(lowID, "Plate A")}, func(id int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	lacking := c.fits.answer
	c.fits.answer = func(q dogma.Request) (dogma.Result, error) { // the one in the fit lacks the skill as well
		r, err := lacking(q)
		for i := range r.Items {
			breaks(&r, "skill", func(v *dogma.Violation) { v.Target.Index, v.Rule.TypeID, v.Rule.Required = i, smallHybrid, 3 })
		}
		return r, err
	}
	need := list(c.ok("find_modules", ask(nil))["better_with_more_skills"])
	if len(need) != 1 || fmt.Sprint(need[0]["missing_skills"]) != "[map[have:0 need:3 skill:Small Hybrid Turret]]" {
		t.Errorf("got %v", need)
	}
}

func TestFindModules_JitaOverMaxPrice(t *testing.T) {
	c, _ := moduleSetup(t, plates(2), func(_ int32, r *dogma.Result) { r.Ship.Stats["ehp"]++ })
	c.m.averages = map[int32]float64{101: 900, 102: 900}
	c.m.jita = map[int32]market.Quote{101: {Sell: 5000}, 102: {Sell: 950}}
	out := c.ok("find_modules", ask(map[string]any{"max_price": 1000}))
	if n := names(out, "modules"); fmt.Sprint(n) != "[Plate 01]" || fmt.Sprint(out["left_out"]) != "map[too_expensive:1]" {
		t.Errorf("%v, left out %v", n, out["left_out"])
	}
}

func TestFindModules_NothingToImproveYet(t *testing.T) {
	c := realModules(t)
	if s := notes(c.ok("find_modules", five("[Retriever, draft]", "mining upgrade", "mining"))); !strings.Contains(s, "nothing in the fit mines yet") {
		t.Errorf("mining: %s", s)
	}
	if s := notes(c.ok("find_modules", five("[Vexor, draft]", "drone damage", "damage"))); !strings.Contains(s, "nothing in the fit does damage yet") {
		t.Errorf("damage: %s", s)
	}
}
