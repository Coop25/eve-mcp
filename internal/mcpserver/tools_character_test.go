package mcpserver

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/skilltrain"
	"github.com/Coop25/eve-mcp/internal/store"
)

// characterToolNames are the tools of tools_character.go that TestPublic_ToolSet expects.
var characterToolNames = []string{"check_fit", "find_modules", "get_activities", "get_character_sheet", "get_fittings", "get_fleet", "get_kills",
	"get_standing_and_loyalty", "plan_route", "plan_skills", "where_is_everyone"}

// characterToolCases are calls that work for Zed, for TestIsolation_Tools.
var characterToolCases = map[string]map[string]any{
	"check_fit":      {"fit": "[Rifter, x]", "compare_with": "[Rifter, y]"},
	"find_modules":   {"fit": "[Rifter, x]", "kind": "armor plate", "goal": "tank"},
	"get_activities": {}, "get_character_sheet": {"character": "Zed"}, "get_fittings": {}, "get_kills": {}, "get_standing_and_loyalty": {},
	"plan_route": {"from": "Jita", "to": "Amarr"}, "plan_skills": {"target": "Guardian"},
}

const (
	jita      = 30000142
	amarr     = 30002187
	jita44    = 60003760
	keepstar  = 1030000000001
	corpA     = 98000001
	ocular    = 9899
	infomorph = 33399
	rifter    = 587
)

// staticAnswers is EVE's public side as far as routes need it.
func staticAnswers(method, path string, body any) (string, error) {
	switch {
	case path == "/universe/ids":
		return `{"systems":[{"id":30000142,"name":"Jita"},{"id":30002187,"name":"Amarr"}],"characters":[{"id":5,"name":"Jita"}]}`, nil
	case strings.HasPrefix(path, "/route/"):
		return `{"route":[30000142,30000144,30002187]}`, nil
	}
	return "", &esi.StatusError{Status: 404}
}

func characterSetup(t *testing.T) *caller {
	c := setup(t)
	seedRef(t, c.ref)
	c.f.answer = staticAnswers
	seedChar(t, c.st, 1, "Zed")
	return c
}

// put stores what EVE sent for an endpoint, synced at t0.
func (c *caller) put(charID int64, endpoint, body string) {
	c.t.Helper()
	must(c.t, c.st.PutDocument(ctx, charID, "", endpoint, json.RawMessage(body), t0))
	c.synced(charID, endpoint)
}

func (c *caller) synced(charID int64, endpoint string) {
	c.t.Helper()
	must(c.t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: charID, Endpoint: endpoint, LastOK: t0}))
}

func (c *caller) named(names map[int64]string) {
	for id, n := range names {
		c.f.names[id] = store.Name{ID: id, Name: n}
	}
}

func notes(out map[string]any) string { return fmt.Sprint(out["notes"]) }

func TestCharacterSheet(t *testing.T) {
	c := characterSetup(t)
	must(t, c.ref.ReplaceRefData(ctx, "b2", []store.RefType{{ID: ocular, Name: "Ocular Filter - Basic"}, {ID: infomorph, Name: "Infomorph Synchronizing", CategoryID: 16}}, nil))
	seedChar(t, c.st, 1, "Zed", store.SkillRow{SkillID: infomorph, TrainedLevel: 4, ActiveLevel: 4})
	c.named(map[int64]string{jita44: "Jita IV\u202e - Moon 4", keepstar: "Null - Keep", corpA: "Corp A"})
	c.put(1, "profile", `{"birthday":"2015-01-01T00:00:00Z","security_status":-1.5}`)
	c.put(1, "corporation_history", `[{"record_id":1,"corporation_id":1000125,"start_date":"2015-01-01T00:00:00Z"},{"record_id":2,"corporation_id":98000001,"start_date":"2020-01-01T00:00:00Z"}]`)
	c.put(1, "remaps", `{"bonus_remaps":2,"accrued_remap_cooldown_date":"2027-01-01T00:00:00Z"}`)
	c.put(1, "clones", `{"home_location":{"location_id":60003760},"jump_clones":[{"jump_clone_id":5,"location_id":1030000000001,"name":"PvP\u200b","implants":[9899]}],"last_clone_jump_date":"2026-12-22T00:00:00Z"}`)
	c.put(1, "implants", `[9899]`)
	c.put(1, "fatigue", `{"jump_fatigue_expire_date":"2026-12-22T13:00:00Z","last_jump_date":"2026-12-22T11:00:00Z"}`)
	c.put(1, "titles", `[{"name":"<color=0xFFFF0000>Boss</color>\u202e"},{}]`)
	out := c.ok("get_character_sheet", nil)
	for k, want := range map[string]any{"birthday": "2015-01-01T00:00:00Z", "security_status": -1.5, "bonus_remaps": 2.0, "home": "Jita IV - Moon 4",
		"next_clone_jump": "2026-12-22T20:00:00Z", "jump_fatigue_until": "2026-12-22T13:00:00Z", "unallocated_sp": 1000.0, "medals": 0.0, "data_as_of": "2026-12-22T10:00:00Z"} {
		if out[k] != want {
			t.Errorf("%s: %v, want %v", k, out[k], want)
		}
	}
	if s := fmt.Sprint(out["titles"], out["implants"]); s != "[Boss] [Ocular Filter - Basic]" {
		t.Errorf("titles and implants %s", s)
	}
	if j := list(out["jump_clones"])[0]; j["name"] != "PvP" || j["location"] != "Null - Keep" || fmt.Sprint(j["implants"]) != "[Ocular Filter - Basic]" {
		t.Errorf("clone %v", j)
	}
	h := list(out["corporation_history"])
	if len(h) != 2 || h[0]["corporation"] != "Corp A" || h[0]["until"] != nil || h[1]["corporation"] != "unknown (1000125)" || h[1]["until"] != "2020-01-01T00:00:00Z" {
		t.Errorf("history %v", h)
	}
	if n := notes(out); !strings.Contains(n, "authorized again") { // medals: no permission
		t.Errorf("notes %s", n)
	}
}

func TestFittings_ListAndEFT(t *testing.T) {
	c := characterSetup(t)
	seedChar(t, c.st, 2, "Abe")
	fit := `{"fitting_id":%d,"name":"%s","description":"","ship_type_id":11987,"items":[
		{"flag":"Cargo","quantity":100,"type_id":3301},{"flag":"HiSlot1","quantity":1,"type_id":3300},{"flag":"HiSlot0","quantity":1,"type_id":26914},{"flag":"DroneBay","quantity":5,"type_id":3335}]}`
	c.put(1, "fittings", "["+fmt.Sprintf(fit, 1, `Logi\u202e`)+","+fmt.Sprintf(fit, 2, "Other")+"]")
	c.put(2, "fittings", "["+fmt.Sprintf(fit, 9, "Logi")+"]")
	out := c.ok("get_fittings", nil)
	l := list(out["fittings"])
	if len(l) != 2 || l[0]["name"] != "Logi" || l[0]["ship"] != "Guardian" || fmt.Sprint(l[0]["characters"]) != "[Abe Zed]" || l[0]["eft"] != nil {
		t.Fatalf("%v", l)
	}
	if l := list(c.ok("get_fittings", map[string]any{"filter": "oth"})["fittings"]); len(l) != 1 || l[0]["name"] != "Other" {
		t.Errorf("filter: %v", l)
	}
	l = list(c.ok("get_fittings", map[string]any{"name": "logi"})["fittings"])
	want := "[Guardian, Logi]\n\nLarge Remote Armor Repairer II\nGunnery\n\nAmarr Cruiser x5\n\nSmall Hybrid Turret x100\n"
	if len(l) != 1 || l[0]["eft"] != want {
		t.Errorf("got %v", l)
	}
	if f, ok := skilltrain.ParseEFT(want); !ok || f.Ship != "Guardian" || len(f.Items) != 4 || f.Items[2].Qty != 5 {
		t.Errorf("cannot be read back: %+v", f)
	}
	if out := c.ok("get_fittings", map[string]any{"name": "nope"}); len(list(out["fittings"])) != 0 || !strings.Contains(notes(out), "nope") {
		t.Errorf("%v", out)
	}
}

func TestFittings_Capped(t *testing.T) {
	c := characterSetup(t)
	var all []string
	for i := range maxFittings + 3 {
		all = append(all, fmt.Sprintf(`{"fitting_id":%d,"name":"F%d","ship_type_id":587,"items":[]}`, i, i))
	}
	c.put(1, "fittings", "["+strings.Join(all, ",")+"]")
	if out := c.ok("get_fittings", nil); len(list(out["fittings"])) != maxFittings || out["omitted"] != 3.0 {
		t.Errorf("omitted %v", out["omitted"])
	}
}

func TestStandingAndLoyalty(t *testing.T) {
	c := characterSetup(t)
	seedChar(t, c.st, 2, "Abe")
	c.named(map[int64]string{500003: "Amarr Empire", 1000125: "CONCORD", 3008416: "Agent\u202e"})
	c.put(1, "loyalty", `[{"corporation_id":1000125,"loyalty_points":10},{"corporation_id":1000126,"loyalty_points":500},{"corporation_id":1,"loyalty_points":0}]`)
	c.put(1, "standings", `[{"from_id":3008416,"from_type":"agent","standing":9},{"from_id":500003,"from_type":"faction","standing":-2.5}]`)
	out := c.ok("get_standing_and_loyalty", nil)
	l := list(out["characters"])
	if len(l) != 1 || !strings.Contains(notes(out), "Abe has to be authorized again") {
		t.Fatalf("%v", out)
	}
	if s := fmt.Sprint(l[0]["loyalty_points"], l[0]["standings"]); s != "[map[corporation:unknown (1000126) points:500] map[corporation:CONCORD points:10]] [map[from:Amarr Empire standing:-2.5 type:faction] map[from:Agent standing:9 type:agent]]" {
		t.Errorf("%s", s)
	}
	l = list(c.ok("get_standing_and_loyalty", map[string]any{"filter": "conc"})["characters"])
	if len(list(l[0]["loyalty_points"])) != 1 || len(list(l[0]["standings"])) != 0 {
		t.Errorf("filter: %v", l)
	}
}

func (c *caller) kill(charID, id int64, at time.Time, victim int64, ship int32, items string) {
	c.t.Helper()
	body := fmt.Sprintf(`{"killmail_id":%d,"killmail_time":%q,"solar_system_id":30000142,"victim":{"character_id":%d,"corporation_id":98000001,"ship_type_id":%d,"damage_taken":1,"items":[%s]},
		"attackers":[{"damage_done":1,"final_blow":false,"character_id":1},{"damage_done":5,"final_blow":true,"faction_id":500010,"ship_type_id":11987}]}`, id, at.Format(time.RFC3339), victim, ship, items)
	_, err := c.st.PutRecords(ctx, charID, "", killRecords, []store.Record{{ID: id, At: at, Body: json.RawMessage(body)}})
	must(c.t, err)
	c.synced(charID, "kills")
}

func TestKills(t *testing.T) {
	c := characterSetup(t)
	seedChar(t, c.st, 2, "Abe")
	c.m.averages = map[int32]float64{guardian: 200, rifter: 5, gunnery: 10}
	c.named(map[int64]string{jita: "Jita", 99: "Victim\u202e", 1: "Zed", 500010: "Guristas", corpA: "Corp A"})
	// Nested, dropped and destroyed; a copy of a blueprint is worth nothing.
	c.kill(1, 10, t0.Add(-time.Hour), 1, guardian, `{"item_type_id":3300,"flag":5,"singleton":0,"quantity_destroyed":2,"items":[{"item_type_id":3300,"flag":5,"singleton":0,"quantity_dropped":1}]},{"item_type_id":3300,"flag":5,"singleton":2,"quantity_dropped":1}`)
	c.kill(1, 11, t0.Add(-2*time.Hour), 99, rifter, "")
	c.kill(2, 11, t0.Add(-2*time.Hour), 99, rifter, "") // the same kill
	c.kill(1, 12, t0.Add(-40*24*time.Hour), 99, rifter, "")
	out := c.ok("get_kills", nil)
	l := list(out["list"])
	if out["kills"] != 1.0 || out["losses"] != 1.0 || out["value_lost"] != 230.0 || out["value_destroyed"] != 5.0 || len(l) != 2 {
		t.Fatalf("%v", out)
	}
	if k := l[0]; k["kind"] != "loss" || k["ship"] != "Guardian" || k["system"] != "Jita" || k["value"] != 230.0 || k["final_blow"] != "Guristas" || k["final_blow_ship"] != "Guardian" || k["attackers"] != 2.0 {
		t.Errorf("loss %v", k)
	}
	if k := l[1]; k["kind"] != "kill" || k["victim"] != "Victim" || fmt.Sprint(k["characters"]) != "[Abe Zed]" || k["ship"] != "Rifter" {
		t.Errorf("kill %v", k)
	}
	if s := list(out["lost_ships"]); len(s) != 1 || s[0]["count"] != 1.0 {
		t.Errorf("lost ships %v", s)
	}
	if out := c.ok("get_kills", map[string]any{"days": 60, "only": "kills", "limit": 1}); out["kills"] != 2.0 || out["losses"] != 0.0 || out["omitted"] != 1.0 || len(list(out["list"])) != 1 {
		t.Errorf("%v", out)
	}
	if _, e := c.call("get_kills", map[string]any{"only": "x"}); !strings.Contains(e, "kills or losses") {
		t.Errorf("%q", e)
	}
}

func TestActivities(t *testing.T) {
	c := characterSetup(t)
	c.named(map[int64]string{3008416: "Agent", 500003: "Amarr Empire", corpA: "Corp A", 77: "Friend"})
	c.put(1, "research_agents", `[{"agent_id":3008416,"points_per_day":50,"remainder_points":10,"skill_type_id":3300,"started_at":"2026-12-12T12:00:00Z"}]`)
	c.put(1, "faction_warfare", `{"faction_id":500003,"current_rank":4,"kills":{"total":20,"last_week":1},"victory_points":{"total":5}}`)
	c.put(1, "freelance_jobs", `[{"id":"a","name":"Mine\u202e","state":"Active","progress":{"current":5,"desired":10},"reward":{"initial":9,"remaining":4},"part":{"contributed":3,"state":"Committed"}},{"id":"b","name":"Other","state":"Active","progress":{}}]`)
	c.put(1, "campaigns", `[{"id":"o1","campaign_id":"c1","contributed":5,"is_committed":true,"last_modified":"2026-12-20T00:00:00Z","status":{"state":"Active","progress":43}}]`)
	c.put(1, "mercenary_dens", `[{"id":1040000000001,"planet_id":40009080,"state":"Running","evolution":{"anarchy":{"level":"Level1"},"development":{"level":"Level2"}},"infomorphs":{"amount":7}}]`)
	c.put(1, "mercenary_operations", `[{"id":"x","mercenary_den_id":1040000000001,"state":"Available","expires":"2026-12-23T00:00:00Z"}]`)
	var skins []string
	for i := range 60 {
		skins = append(skins, fmt.Sprintf(`{"skinr_id":"s%d","activated":true,"unactivated":%d,"name":"Skin %d","ship_type_id":11987}`, i, i, i))
	}
	c.put(1, "skins", "["+strings.Join(skins, ",")+"]")
	c.put(1, "skin_sales", `[{"id":"k","skinr_id":"s1","state":"sold","quantity":1,"price":{"plex":9},"created":"2026-12-02T00:00:00Z"},{"id":"l","skinr_id":"s1","state":"listed","quantity":3,"price":{"plex":50},"expires":"2027-01-01T00:00:00Z"}]`)
	c.put(1, "medals", `[{"medal_id":3,"title":"Brave","reason":"r","corporation_id":98000001,"date":"2024-01-01T00:00:00Z"}]`)
	c.put(1, "access_lists", `[{"id":2,"name":"Friends","membership":{"characters":[{"character_id":77,"access":"Allowed"},{"character_id":1,"access":"Admin"}],"corporations":[{"corporation_id":98000001,"access":"Blocked"}]}}]`)
	out := c.ok("get_activities", nil)
	a := list(out["characters"])[0]
	if r := list(a["research"])[0]; r["points"] != 510.0 || r["agent"] != "Agent" || r["skill"] != "Gunnery" {
		t.Errorf("research %v", r)
	}
	if j := list(a["freelance_jobs"]); j[0]["name"] != "Mine" || j[0]["my_contribution"] != 3.0 || j[1]["my_contribution"] != nil {
		t.Errorf("jobs %v", j)
	}
	if o := list(a["mercenary_operations"])[0]; o["planet"] != "Jita III" {
		t.Errorf("operation %v", o)
	}
	if s := list(a["skins"]); len(s) != 25 || s[0]["name"] != "Skin 59" || a["omitted"] != 35.0 {
		t.Errorf("%d skins, omitted %v", len(s), a["omitted"])
	}
	if l := list(a["access_lists"])[0]; l["members"] != 3.0 || fmt.Sprint(l["allowed"], l["blocked"]) != "[Friend] [Corp A]" {
		t.Errorf("access list %v", l)
	}
	if a["faction_warfare"].(map[string]any)["faction"] != "Amarr Empire" || list(a["campaigns"])[0]["progress"] != 43.0 || list(a["medals"])[0]["date"] != "2024-01-01" || list(a["skins_for_sale"])[0]["plex"] != 50.0 {
		t.Errorf("%v", a)
	}
	c.f.asked = nil
	a = list(c.ok("get_activities", map[string]any{"about": "Medals"})["characters"])[0]
	if a["medals"] == nil || a["skins"] != nil || !slices.Equal(c.f.asked, []string{"medals"}) {
		t.Errorf("about medals: %v, asked %v", a, c.f.asked)
	}
	if _, e := c.call("get_activities", map[string]any{"about": "mail"}); !strings.Contains(e, "research, ") {
		t.Errorf("%q", e)
	}
}

func TestPlanSkills(t *testing.T) {
	c := characterSetup(t)
	seedChar(t, c.st, 1, "Zed", store.SkillRow{SkillID: amarrCruiser, TrainedLevel: 4, ActiveLevel: 4, SP: 226275})
	// 27 perception is 24 and an implant with 3; the others are 17, 17, 20 and 21.
	must(t, c.st.SetAttributes(ctx, 1, store.Attributes{Charisma: 17, Intelligence: 17, Memory: 20, Perception: 27, Willpower: 21, UpdatedAt: t0}))
	c.put(1, "implants", `[9899]`)
	c.put(1, "remaps", `{"accrued_remap_cooldown_date":"2027-01-01T00:00:00Z"}`)
	out := c.ok("plan_skills", map[string]any{"target": "Guardian"})
	p := list(out["plans"])[0]
	steps := list(p["steps"])
	// Amarr Cruiser 5: 1053725 SP at 37.5 per minute; then Logistics Cruisers 1: 1500 at 34.5.
	if len(steps) != 2 || steps[0]["skill"] != "Amarr Cruiser" || steps[0]["level"] != 5.0 || steps[0]["training_time"] != "19d 12h 20m" || steps[1]["skill"] != "Logistics Cruisers" ||
		p["sp"] != 1055225.0 || p["large_skill_injectors"] != 3.0 || p["alpha_limited"] != false {
		t.Fatalf("%v", out)
	}
	r := p["best_remap"].(map[string]any)
	if a := r["attributes"].(map[string]any); a["perception"] != 27.0 || a["willpower"] != 21.0 || a["memory"] != 17.0 || r["available_now"] != false || r["available_on"] != "2027-01-01T00:00:00Z" {
		t.Errorf("remap %v", r)
	}
	if r["saves"] == "0m" {
		t.Error("saves nothing")
	}
}

func TestPlanSkills_Targets(t *testing.T) {
	c := characterSetup(t)
	for target, want := range map[string]string{
		"gunnery V":                        "Gunnery 1,Gunnery 2,Gunnery 3,Gunnery 4,Gunnery 5",
		"Gunnery":                          "Gunnery 1",
		"Large Remote Armor Repairer II":   "Gunnery 1,Gunnery 2",
		"Small Hybrid Turret 2; Gunnery 1": "Gunnery 1,Small Hybrid Turret 1,Small Hybrid Turret 2",
		"[Guardian, X]\nLarge Remote Armor Repairer II x2": "Gunnery 1,Gunnery 2,Amarr Cruiser 1,Amarr Cruiser 2,Amarr Cruiser 3,Amarr Cruiser 4,Amarr Cruiser 5,Logistics Cruisers 1",
	} {
		out := c.ok("plan_skills", map[string]any{"target": target})
		var got []string
		for _, s := range list(list(out["plans"])[0]["steps"]) {
			got = append(got, fmt.Sprintf("%v %v", s["skill"], s["level"]))
		}
		if strings.Join(got, ",") != want || len(out["unknown_items"].([]any)) != 0 {
			t.Errorf("%q: %v, unknown %v", target, got, out["unknown_items"])
		}
	}
	out := c.ok("plan_skills", map[string]any{"target": "Gunery 5\nGunnery 1"})
	if fmt.Sprint(out["unknown_items"]) != "[Gunery 5]" || len(list(out["plans"])) != 1 {
		t.Errorf("%v", out)
	}
	if out := c.ok("plan_skills", map[string]any{"target": "Nonsense"}); len(list(out["plans"])) != 0 || fmt.Sprint(out["unknown_items"]) != "[Nonsense]" {
		t.Errorf("%v", out)
	}
}

func TestPlanSkills_WithoutImplantsNoRemap(t *testing.T) {
	c := characterSetup(t)
	out := c.ok("plan_skills", map[string]any{"target": "Gunnery 3"})
	p := list(out["plans"])[0]
	if p["best_remap"] != nil || p["training_time"] == "unknown" || !strings.Contains(notes(out), "no remap for Zed") {
		t.Errorf("%v", out)
	}
}

// An implant the reference data does not have yet may add something.
func TestPlanSkills_UnknownImplant(t *testing.T) {
	c := characterSetup(t)
	c.put(1, "implants", `[9899,123456]`)
	out := c.ok("plan_skills", map[string]any{"target": "Gunnery 3"})
	if list(out["plans"])[0]["best_remap"] != nil || !strings.Contains(notes(out), "no remap for Zed") {
		t.Errorf("%v", out)
	}
}

// Without reference data the names come from EVE and the rest is left out.
func TestCharacterTools_NoReferenceData(t *testing.T) {
	c := characterSetup(t)
	must(t, c.ref.ReplaceRefData(ctx, "", nil, nil))
	c.put(1, "mercenary_dens", `[{"id":1,"planet_id":40009080,"state":"Running"}]`)
	c.f.answer = func(method, path string, body any) (string, error) {
		if path == "/universe/names" {
			return `[{"id":30000142,"name":"Jita","category":"solar_system"},{"id":30000144,"name":"Edge"},{"id":30002187,"name":"Amarr"}]`, nil
		}
		return staticAnswers(method, path, body)
	}
	out := c.ok("plan_route", map[string]any{"from": "Jita", "to": "Amarr"})
	if fmt.Sprint(out["route"]) != "[map[system:Jita] map[system:Edge] map[system:Amarr]]" || !strings.Contains(notes(out), "not known yet") {
		t.Errorf("%v", out)
	}
	dens := list(list(c.ok("get_activities", map[string]any{"about": "mercenary"})["characters"])[0]["mercenary_dens"])
	if dens[0]["planet"] != "planet 40009080" {
		t.Errorf("%v", dens)
	}
	for tool, args := range map[string]map[string]any{"plan_skills": {"target": "Guardian"}, "save_fitting": {"eft": "[Guardian, x]", "character": "Zed"}} {
		if tool == "save_fitting" {
			may(t, c.st, 1, perms.Options...)
		}
		if _, e := c.call(tool, args); !strings.Contains(e, "not loaded yet") {
			t.Errorf("%s: %q", tool, e)
		}
	}
}

func TestPlanRoute(t *testing.T) {
	c := characterSetup(t)
	var body any
	var path string
	c.f.answer = func(method, p string, b any) (string, error) {
		if strings.HasPrefix(p, "/route/") {
			path, body = method+" "+p, b
		}
		return staticAnswers(method, p, b)
	}
	out := c.ok("plan_route", map[string]any{"from": "jita", "to": "Amarr", "prefer": "Safer", "avoid": "Jita"})
	if path != "POST /route/30000142/30002187" || fmt.Sprint(body) != "map[avoid_systems:[30000142] preference:Safer]" {
		t.Errorf("asked %s %v", path, body)
	}
	if out["jumps"] != 2.0 || out["from"] != "Jita" || out["to"] != "Amarr" || out["high_sec_systems"] != 1.0 || out["low_sec_systems"] != 1.0 || out["null_sec_systems"] != 1.0 {
		t.Errorf("%v", out)
	}
	if s := fmt.Sprint(out["route"]); s != "[map[security:0.9 system:Jita] map[security:0.1 system:Edge] map[security:-0.3 system:Amarr]]" {
		t.Errorf("%s", s)
	}
	for _, bad := range []struct{ to, prefer, want string }{{"Nowhere\u202e", "", `"Nowhere"`}, {"Amarr", "fast", "safer"}, {"", "", "to is empty"}} {
		if _, e := c.call("plan_route", map[string]any{"from": "Jita", "to": bad.to, "prefer": bad.prefer}); !strings.Contains(e, bad.want) {
			t.Errorf("%+v: %q", bad, e)
		}
	}
}

// Without the option, not even to find the start may a character be located.
func TestPlanRoute_FromWhereTheCharacterIs(t *testing.T) {
	c := characterSetup(t)
	args := map[string]any{"to": "Amarr"}
	if _, e := c.call("plan_route", args); !strings.Contains(e, "does not have the location option on") || len(c.f.calls) != 0 {
		t.Errorf("%q, calls %v", e, c.f.calls)
	}
	must(t, c.st.SetOptions(ctx, 1, []string{perms.Location}, store.Synced{}))
	c.f.answer = func(method, path string, body any) (string, error) {
		if path == "/characters/1/location" {
			return `{"solar_system_id":30000142}`, nil
		}
		return staticAnswers(method, path, body)
	}
	if out := c.ok("plan_route", args); out["from"] != "Jita" {
		t.Errorf("%v", out)
	}
}

// Every text from EVE in every tool here is sanitized (SEC-21).
func TestCharacterTools_Sanitized(t *testing.T) {
	c := characterSetup(t)
	const evil = `Bad\u202e\u200b\u001b`
	const bad = "Bad\u202e\u200b\x1b"
	must(t, c.st.UpsertCharacter(ctx, store.Character{ID: 1, Name: bad + "Pilot", TokenStatus: store.TokenOK, RefreshTokenEnc: []byte("x"), AddedAt: t0}))
	for _, id := range []int64{jita, 99, corpA, 500010, 500003, 1, 77} {
		c.f.names[id] = store.Name{ID: id, Name: bad + "Name"}
	}
	c.put(1, "titles", `[{"name":"`+evil+`Title"}]`)
	c.put(1, "clones", `{"home_location":{"location_id":99},"jump_clones":[{"location_id":99,"name":"`+evil+`Clone"}]}`)
	c.put(1, "corporation_history", `[{"corporation_id":98000001,"start_date":"2020-01-01T00:00:00Z"}]`)
	c.put(1, "fittings", `[{"fitting_id":1,"name":"`+evil+`Fit","description":"`+evil+`Text","ship_type_id":587,"items":[]}]`)
	c.put(1, "standings", `[{"from_id":500003,"from_type":"`+evil+`Type","standing":1}]`)
	c.put(1, "loyalty", `[{"corporation_id":98000001,"loyalty_points":1}]`)
	c.put(1, "freelance_jobs", `[{"name":"`+evil+`Job","state":"`+evil+`"}]`)
	c.put(1, "skins", `[{"name":"`+evil+`Skin"}]`)
	c.put(1, "skin_sales", `[{"name":"`+evil+`Sale","state":"`+evil+`"}]`)
	c.put(1, "medals", `[{"title":"`+evil+`Medal","reason":"`+evil+`Reason","corporation_id":98000001}]`)
	c.put(1, "mercenary_dens", `[{"id":1,"planet_id":7,"state":"`+evil+`"}]`)
	c.put(1, "access_lists", `[{"name":"`+evil+`List","membership":{"characters":[{"character_id":77,"access":"Allowed"}]}}]`)
	c.kill(1, 5, t0, 99, rifter, "")
	seen := ""
	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"get_character_sheet", nil}, {"get_fittings", nil}, {"get_fittings", map[string]any{"name": bad + "Fit"}}, {"get_fittings", map[string]any{"name": bad + "NoFit"}},
		{"get_standing_and_loyalty", nil}, {"get_kills", nil}, {"get_activities", nil}, {"plan_skills", map[string]any{"target": bad + "Item"}},
		{"plan_route", map[string]any{"from": "Jita", "to": bad + "System"}}, {"plan_route", map[string]any{"to": "Amarr"}},
	} {
		out, e := c.call(call.tool, call.args)
		b := fmt.Sprint(out) + e
		if strings.ContainsAny(b, "\u202e\u200b\x1b") {
			t.Errorf("%s %v: %q", call.tool, call.args, b)
		}
		seen += b
	}
	for _, want := range []string{"BadPilot", "BadName", "BadTitle", "BadClone", "BadFit", "BadText", "BadNoFit", "BadType", "BadJob", "BadSkin", "BadSale", "BadMedal", "BadReason", "Edge II", "BadList", "BadItem", "BadSystem"} {
		if !strings.Contains(seen, want) {
			t.Errorf("%s never appeared, so nothing was checked", want)
		}
	}
}
