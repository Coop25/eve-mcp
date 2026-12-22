package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// corporationToolNames are the tools of tools_corporation.go that TestPublic_ToolSet expects.
var corporationToolNames = []string{"get_corp_overview", "get_corp_wallets", "search_corp_assets", "get_corp_structures", "get_corp_industry",
	"get_corp_market_and_contracts", "get_corp_members", "get_corp_mining", "get_corp_kills"}

const (
	ourCorp   = 98000001
	otherCorp = 98000002
	corpDrill = 1_000_000_000_011
	corpOre   = 45490
)

// corpChar adds a character with corporation data on, whose data of it was
// synced at.
func (c *caller) corpChar(id int64, name string, corp int64, at time.Time, roles ...string) {
	c.t.Helper()
	seedChar(c.t, c.st, id, name)
	must(c.t, c.st.UpsertCharacter(ctx, store.Character{ID: id, Name: name, Scopes: perms.Scopes(perms.Options), TokenStatus: store.TokenOK, RefreshTokenEnc: []byte("x"), AddedAt: t0}))
	must(c.t, c.st.SetOptions(ctx, id, []string{perms.Corporation}, store.Synced{}))
	must(c.t, c.st.SetAffiliation(ctx, id, corp, 0, fmt.Sprintf("Corp\u200b %d", corp-98000000), ""))
	c.corpDoc(id, "roles", syncer.Roles{Roles: roles}, at)
}

func (c *caller) corpDoc(id int64, name string, v any, at time.Time) {
	c.t.Helper()
	must(c.t, c.st.PutDocument(ctx, id, perms.Corporation, name, v, at))
	must(c.t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: name, LastOK: at}))
}

func corpRecord(id int64, at time.Time, v any) store.Record {
	b, _ := json.Marshal(v)
	return store.Record{ID: id, At: at, Body: b}
}

func (c *caller) corpRecords(id int64, endpoint, kind string, at time.Time, list ...store.Record) {
	c.t.Helper()
	_, err := c.st.PutRecords(ctx, id, perms.Corporation, kind, list)
	must(c.t, err)
	must(c.t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: endpoint, LastOK: at}))
}

func corpSetup(t *testing.T) *caller {
	c := rich(t) // for items, places and prices
	must(t, c.st.DeleteCharacter(ctx, 1))
	for id, n := range map[int64]store.Name{corpDrill: {Name: "Perimeter - \u202eDrill", Category: "structure"}, 50: {Name: "Ann\u200ba"}, 51: {Name: "Ben"}, 52: {Name: "Cat"}, ourCorp: {Name: "Corp 1"}} {
		c.f.names[id] = n
	}
	return c
}

func corpNotes(out map[string]any) string { return fmt.Sprint(out["notes"]) }

func TestCorp_WhichCorporation(t *testing.T) {
	c := corpSetup(t)
	seedChar(t, c.st, 9, "Plain")
	if _, e := c.call("get_corp_wallets", nil); !strings.Contains(e, "no character has corporation data turned on") {
		t.Errorf("option off: %q", e)
	}
	c.corpChar(8, "Rookie", 1000006, t0)
	if _, e := c.call("get_corp_wallets", nil); !strings.Contains(e, "player corporation") {
		t.Errorf("NPC corporation: %q", e)
	}
	c.corpChar(1, "Zed", ourCorp, t0, "Accountant")
	c.corpDoc(1, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 5}}, t0)
	if out := c.ok("get_corp_wallets", nil); out["corporation"] != "Corp 1" || out["total_balance"] != 5.0 {
		t.Errorf("the only one: %v", out)
	}
	c.corpChar(2, "Abe", otherCorp, t0, "Accountant")
	c.corpDoc(2, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 7}}, t0)
	if _, e := c.call("get_corp_wallets", nil); !strings.Contains(e, "Corp 1") || !strings.Contains(e, "Corp 2") {
		t.Errorf("two of them: %q", e)
	}
	if out := c.ok("get_corp_wallets", map[string]any{"corporation": "corp 2"}); out["total_balance"] != 7.0 {
		t.Errorf("by name: %v", out)
	}
	if _, e := c.call("get_corp_wallets", map[string]any{"corporation": "Corp 3\u202e"}); !strings.Contains(e, `unknown corporation "Corp 3"`) {
		t.Errorf("unknown: %q", e)
	}
}

// Two characters in one corporation have the same data: it counts once, the
// newest state wins, and what only one of them kept is not lost.
func TestCorp_TwoCharactersCountOnce(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Accountant")
	c.corpChar(2, "Abe", ourCorp, t0, "Junior_Accountant")
	c.corpChar(3, "Kim", ourCorp, t0) // had the role once
	c.corpDoc(1, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 5}}, t0.Add(-time.Hour))
	c.corpDoc(2, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 8}}, t0)
	c.corpDoc(3, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 1000}}, t0.Add(time.Minute))
	e := func(id int64, isk float64) store.Record {
		at := t0.Add(-time.Duration(id) * time.Hour)
		return corpRecord(id, at, esidata.JournalEntry{ID: id, Date: at, RefType: "bounty_prizes", Amount: isk})
	}
	c.corpRecords(1, "corp_journal", "corp_journal_1", t0.Add(-2*time.Hour), e(2, 10), e(3, 20))
	c.corpRecords(2, "corp_journal", "corp_journal_1", t0.Add(-time.Hour), e(1, 5), e(2, 10))
	out := c.ok("get_corp_wallets", nil)
	if out["total_balance"] != 8.0 || out["income"] != 35.0 || len(list(out["entries"])) != 3 || out["data_as_of"] != "2026-12-22T11:00:00Z" {
		t.Errorf("%v", out)
	}
}

// A character that changes its corporation while a tool reads must not make
// the new one's data appear under the old one's name.
func TestCorp_ChangeDuringTool(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Accountant")
	v, err := (&deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, now: func() time.Time { return t0 }}).openCorp(ctx, "")
	must(t, err)
	defer v.stop()
	if _, err := v.finish(ctx); err != nil {
		t.Fatal(err)
	}
	must(t, c.st.SetAffiliation(ctx, 1, otherCorp, 0, "Other", ""))
	if _, err := v.finish(ctx); err == nil {
		t.Error("other corporation: no error")
	}
	must(t, c.st.SetAffiliation(ctx, 1, ourCorp, 0, "Corp", ""))
	must(t, c.st.SetOptions(ctx, 1, nil, store.Synced{}))
	if _, err := v.finish(ctx); err == nil {
		t.Error("option off: no error")
	}
}

// Another user's corporation is as unknown as one that does not exist.
func TestCorp_IsolationOfUsers(t *testing.T) {
	e := newEndpoint(t)
	for _, u := range []struct {
		st   *store.User
		id   int64
		name string
	}{{e.users.Of(e.users.A).Store, 70, "Anna's"}, {e.users.Of(e.users.B).Store, 71, "Quorra's"}} {
		c := &caller{t: t, st: u.st}
		c.corpChar(u.id, "Pilot"+u.name, ourCorp+u.id, t0, "Director")
		must(t, u.st.SetAffiliation(ctx, u.id, ourCorp+u.id, 0, u.name+" corp", ""))
		c.corpDoc(u.id, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: float64(1000 + u.id)}}, t0)
	}
	ask := func(tool, corp string) string {
		s := e.request(call(tool, map[string]any{"corporation": corp})).Body.String()
		if corp == "" {
			return s
		}
		return strings.ReplaceAll(s, corp, "ASKED")
	}
	if s := ask("get_corp_wallets", ""); !strings.Contains(s, "1070") || strings.Contains(s, "1071") {
		t.Fatalf("Anna's own: %s", s)
	}
	for _, tool := range corporationToolNames {
		unknown := ask(tool, "Nobody-at-all")
		if !strings.Contains(unknown, "unknown corporation") {
			t.Errorf("%s: %s", tool, unknown)
		}
		for _, other := range []string{"Quorra's corp", fmt.Sprint(ourCorp + 71), "PilotQuorra's"} {
			if got := ask(tool, other); got != unknown {
				t.Errorf("%s for %s: %s", tool, other, got)
			}
		}
	}
}

func TestCorpTools_NothingSynced(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0)
	for _, tool := range corporationToolNames {
		out := c.ok(tool, nil)
		clean(t, out)
		if out["corporation"] != "Corp 1" || tool != "get_corp_overview" && !strings.Contains(corpNotes(out), "none of my characters there has a role for it") && !strings.Contains(corpNotes(out), "not synced yet") {
			t.Errorf("%s: %v", tool, out)
		}
	}
	if out := c.ok("get_corp_kills", nil); !strings.Contains(corpNotes(out), "Director") || out["data_as_of"] != never {
		t.Errorf("%v", out)
	}
}

func TestCorpOverview(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Accountant", "Station_Manager")
	info := esidata.CorpInfo{Name: "x", Ticker: "ABC\u202e", CEOID: 50, MemberCount: 12, HomeStationID: stationID}
	info.TaxRates.ISK = 7.5
	c.corpDoc(1, "corp_info", info, t0)
	c.corpDoc(1, "corp_wallets", []esidata.CorpWallet{{Division: 1, Balance: 5.25}, {Division: 2, Balance: 1}}, t0)
	soon, late := t0.Add(48*time.Hour), t0.AddDate(0, 1, 0)
	c.corpDoc(1, "corp_structures", []esidata.CorpStructure{{ID: 1, Name: "Fine", SystemID: jitaID, State: "shield_vulnerable", FuelExpires: &late}, {ID: 2, Name: "Low", SystemID: jitaID, State: "shield_vulnerable", FuelExpires: &soon}}, t0)
	c.corpDoc(1, "corp_contacts", []esidata.CorpContact{{ID: 51, Type: "character", Standing: 5}, {ID: 52, Type: "character", Standing: -10}}, t0)
	c.corpDoc(1, "corp_medals", []esidata.CorpMedal{{ID: 1, Title: "Brave\u200b", Created: t0}}, t0)
	out := c.ok("get_corp_overview", map[string]any{"include": "Contacts, medals"})
	clean(t, out)
	if out["ticker"] != "ABC" || out["ceo"] != "Anna" || out["members"] != 12.0 || out["tax_percent"] != 7.5 || out["wallet_total"] != 6.25 {
		t.Errorf("%v", out)
	}
	if l := list(out["structures_needing_attention"]); len(l) != 1 || l[0]["name"] != "Low" {
		t.Errorf("attention %v", l)
	}
	if s := fmt.Sprint(out["available_data"]); !strings.Contains(s, "Corporation wallets") || strings.Contains(s, "Corporation assets") {
		t.Errorf("available %s", s)
	}
	if s := fmt.Sprint(out["missing_data"]); !strings.Contains(s, "data:Corporation assets why:none of my characters there has a role for it: Director") {
		t.Errorf("missing %s", s)
	}
	sections := out["sections"].(map[string]any)
	if l := list(sections["contacts"]); len(l) != 2 || l[0]["name"] != "Cat" || l[0]["standing"] != -10.0 {
		t.Errorf("contacts %v", l)
	}
	if l := list(sections["medals"]); len(l) != 1 || l[0]["name"] != "Brave" || l[0]["count"] != nil {
		t.Errorf("medals %v", l)
	}
	if _, e := c.call("get_corp_overview", map[string]any{"include": "secrets"}); !strings.Contains(e, "unknown section") {
		t.Errorf("%q", e)
	}
	if out := c.ok("get_corp_overview", nil); out["sections"] != nil {
		t.Errorf("sections nobody asked for: %v", out["sections"])
	}
}

func TestCorpWallets(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	c.corpDoc(1, "corp_divisions", esidata.CorpDivisions{Wallet: []esidata.CorpDivision{{Division: 2, Name: "Ship\u202e fund"}}}, t0)
	c.corpDoc(1, "corp_wallets", []esidata.CorpWallet{{Division: 2, Balance: 50}, {Division: 1, Balance: 100}}, t0)
	e := func(id int64, age int, kind string, isk float64, from, to int64, reason string) store.Record {
		at := t0.AddDate(0, 0, -age)
		return corpRecord(id, at, esidata.JournalEntry{ID: id, Date: at, RefType: kind, Amount: isk, FirstPartyID: from, SecondPartyID: to, Reason: reason})
	}
	c.corpRecords(1, "corp_journal", "corp_journal_1", t0, e(1, 1, "player_donation", 1000, 50, ourCorp, "for\u200b ships"), e(2, 2, "corporation_account_withdrawal", -30, ourCorp, ourCorp, ""), e(3, 40, "player_donation", 7, 51, ourCorp, ""))
	c.corpRecords(1, "corp_journal", "corp_journal_2", t0, e(2, 2, "corporation_account_withdrawal", 30, ourCorp, ourCorp, ""), e(4, 3, "office_rental_fee", -200, ourCorp, 52, ""))
	out := c.ok("get_corp_wallets", nil)
	clean(t, out)
	b := list(out["balances"])
	if len(b) != 2 || b[0]["name"] != "Master Wallet" || b[1]["name"] != "Ship fund" || out["total_balance"] != 150.0 {
		t.Errorf("balances %v", b)
	}
	if out["income"] != 1000.0 || out["spending"] != 200.0 || out["moved_between_divisions"] != 30.0 || len(list(out["by_type"])) != 2 {
		t.Errorf("%v", out)
	}
	if l := list(out["entries"]); len(l) != 4 || l[0]["from"] != "Anna" || l[0]["reason"] != "for ships" || l[0]["type"] != "player donation" {
		t.Errorf("entries %v", l)
	}
	if out := c.ok("get_corp_wallets", map[string]any{"filter": "player donation", "days": 60, "limit": 1}); out["income"] != 1007.0 || len(list(out["entries"])) != 1 || out["omitted"] != 1.0 {
		t.Errorf("filtered %v", out)
	}
	if out := c.ok("get_corp_wallets", map[string]any{"division": 2}); out["total_balance"] != 50.0 || out["moved_between_divisions"] != 30.0 || out["income"] != 0.0 || out["spending"] != 200.0 {
		t.Errorf("one division %v", out)
	}
	if out := c.ok("get_corp_wallets", map[string]any{"division": 1}); out["moved_between_divisions"] != -30.0 {
		t.Errorf("the one that paid %v", out)
	}
	if _, e := c.call("get_corp_wallets", map[string]any{"division": 8}); !strings.Contains(e, "1 to 7") {
		t.Errorf("%q", e)
	}
}

func TestCorpAssets(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	c.corpDoc(1, "corp_divisions", esidata.CorpDivisions{Hangar: []esidata.CorpDivision{{Division: 2, Name: "Minerals"}}}, t0)
	yes := true
	c.corpDoc(1, "corp_assets", esidata.Assets{Names: map[int64]string{11: "Ore\u202e box"}, Items: []esidata.Asset{
		{ItemID: 10, TypeID: 27, Quantity: 1, LocationID: stationID, LocationFlag: "OfficeFolder", Singleton: true},
		{ItemID: 11, TypeID: vault, Quantity: 1, LocationID: 10, LocationFlag: "CorpSAG2", Singleton: true},
		{ItemID: 12, TypeID: tritanium, Quantity: 100, LocationID: 11, LocationFlag: "Unlocked"},
		{ItemID: 13, TypeID: tritanium, Quantity: 50, LocationID: 11, LocationFlag: "Unlocked"},
		{ItemID: 14, TypeID: tritanium, Quantity: 7, LocationID: 10, LocationFlag: "CorpSAG1"},
		{ItemID: 15, TypeID: ravenBP, Quantity: 1, LocationID: citadel, LocationFlag: "CorpDeliveries", Singleton: true, BlueprintCopy: &yes},
	}}, t0)
	log := esidata.CorpContainerLog{Time: t0, Action: "add", CharacterID: 50, ContainerID: 11, ContainerTypeID: vault, LocationID: 10, LocationFlag: "CorpSAG2", TypeID: tritanium, Quantity: 50}
	c.corpRecords(1, "corp_container_logs", "corp_container_logs", t0, corpRecord(1, t0, log))
	out := c.ok("search_corp_assets", map[string]any{"item": "tritan", "container_log": true})
	clean(t, out)
	l := list(out["items"])
	if out["stacks"] != 3.0 || out["quantity"] != 157.0 || out["value"] != 785.0 || len(l) != 2 {
		t.Fatalf("%v", out)
	}
	if l[0]["quantity"] != 150.0 || l[0]["container"] != "Ore box (Large Secure Container)" || l[0]["division"] != "Minerals" || l[0]["location"] != "Jita IV - Moon 4" || l[1]["division"] != "Division 1" || l[1]["container"] != nil {
		t.Errorf("%v", l)
	}
	if g := list(out["container_log"]); len(g) != 1 || g[0]["who"] != "Anna" || g[0]["item"] != "Tritanium" || g[0]["division"] != "Minerals" || g[0]["location"] != "Jita IV - Moon 4" {
		t.Errorf("log %v", g)
	}
	for _, x := range []struct {
		args   map[string]any
		stacks float64
	}{{map[string]any{"division": "minerals"}, 3}, {map[string]any{"division": "1"}, 1}, {map[string]any{"location": "perimeter"}, 1}, {map[string]any{"item": "ore box"}, 1}, {nil, 5}} {
		if out := c.ok("search_corp_assets", x.args); out["stacks"] != x.stacks || out["container_log"] != nil {
			t.Errorf("%v: %v", x.args, out)
		}
	}
	if out := c.ok("search_corp_assets", map[string]any{"item": "raven"}); out["value"] != 0.0 {
		t.Errorf("a blueprint copy has a value: %v", out)
	}
}

func TestCorpStructures_UrgentFirst(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	in := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	const day = 24 * time.Hour
	s := func(name, state string, fuel, ends *time.Time, services ...esidata.CorpStructureService) esidata.CorpStructure {
		return esidata.CorpStructure{Name: name, TypeID: vault, SystemID: jitaID, State: state, FuelExpires: fuel, StateEnds: ends, Services: services}
	}
	c.corpDoc(1, "corp_structures", []esidata.CorpStructure{
		s("Fine", "shield_vulnerable", in(30*day), nil, esidata.CorpStructureService{Name: "Market", State: "online"}),
		s("Empty", "shield_vulnerable", nil, nil, esidata.CorpStructureService{Name: "Cloning\u202e", State: "offline"}),
		s("Low", "shield_vulnerable", in(36*time.Hour), nil),
		s("Hit", "armor_reinforce", in(30*day), in(5*time.Hour)),
	}, t0)
	c.corpDoc(1, "corp_starbases", []esidata.CorpStarbase{{TypeID: vault, SystemID: jitaID, State: "online"}, {TypeID: vault, SystemID: jitaID, State: "reinforced", MoonID: 40009081, ReinforcedUntil: in(day), Fuels: []esidata.CorpQuantity{{TypeID: tritanium, Quantity: 9}}}}, t0)
	c.corpDoc(1, "corp_skyhooks", []esidata.CorpSkyhook{{ID: 1, PlanetID: 40009080, State: "ShieldVulnerable"}}, t0)
	hub := esidata.CorpSovHub{SystemID: perimeter}
	must(t, json.Unmarshal([]byte(`{"last_updated":"2026-12-22T12:00:00Z","reagents":[{"type_id":34,"amount":480,"burning_per_hour":10}]}`), &hub.ReagentBay))
	c.corpDoc(1, "corp_sov_hubs", []esidata.CorpSovHub{hub}, t0)
	out := c.ok("get_corp_structures", nil)
	clean(t, out)
	var names []any
	for _, s := range list(out["structures"]) {
		names = append(names, s["name"])
	}
	if fmt.Sprint(names) != "[Hit Low Empty Fine]" {
		t.Errorf("order %v", names)
	}
	l := list(out["structures"])
	if l[1]["fuel_days_left"] != 1.5 || fmt.Sprint(l[2]["attention"]) != "[no fuel services offline]" || l[2]["fuel_days_left"] != nil || len(l[3]["attention"].([]any)) != 0 || l[0]["state_ends"] != "2026-12-22T17:00:00Z" {
		t.Errorf("%v", l)
	}
	if b := list(out["starbases"]); len(b) != 2 || b[0]["moon"] != "Jita III - Moon 1" || b[1]["moon"] != nil || len(list(b[0]["fuel"])) != 1 {
		t.Errorf("starbases %v", b)
	}
	if h := list(out["skyhooks"]); len(h) != 1 || h[0]["planet"] != "Jita III" {
		t.Errorf("skyhooks %v", h)
	}
	if h := list(out["sovereignty_hubs"]); len(h) != 1 || list(h[0]["reagents"])[0]["days_left"] != 2.0 {
		t.Errorf("hubs %v", h)
	}
	if !strings.Contains(corpNotes(out), "Customs offices: not synced yet") {
		t.Errorf("notes %v", corpNotes(out))
	}
	if out := c.ok("get_corp_structures", map[string]any{"limit": 1}); len(list(out["structures"])) != 1 || out["omitted"] != 4.0 {
		t.Errorf("limit: %v", out["omitted"])
	}
}

func TestCorpIndustry(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	job := func(id int64, status string, start, end time.Duration) store.Record {
		return corpRecord(id, t0.Add(start), esidata.CorpJob{ID: id, Activity: 1, BlueprintTypeID: ravenBP, ProductTypeID: raven, FacilityID: corpDrill, InstallerID: 50, Runs: 2, Status: status, Start: t0.Add(start), End: t0.Add(end)})
	}
	c.corpRecords(1, "corp_jobs", "corp_jobs", t0, job(1, "active", -time.Hour, 5*time.Hour), job(2, "active", -3*time.Hour, -time.Hour), job(3, "delivered", -99*time.Hour, -50*time.Hour), job(4, "delivered", -2400*time.Hour, -2300*time.Hour))
	c.corpDoc(1, "corp_blueprints", []esidata.CorpBlueprint{{ItemID: 1, TypeID: ravenBP, Quantity: -2, ME: 2, Runs: 5}, {ItemID: 2, TypeID: ravenBP, Quantity: -2, ME: 2, Runs: 5}, {ItemID: 3, TypeID: ravenBP, Quantity: -1, ME: 10, TE: 20, Runs: -1}, {ItemID: 4, TypeID: tritanium, Quantity: 3, Runs: -1}}, t0)
	out := c.ok("get_corp_industry", map[string]any{"filter": "raven"})
	clean(t, out)
	l := list(out["jobs"])
	if len(l) != 2 || l[0]["status"] != "ready" || l[1]["status"] != "active" || l[1]["installer"] != "Anna" || l[1]["product"] != "Raven" || l[1]["activity"] != "manufacturing" || l[1]["facility"] != "Perimeter - Drill" {
		t.Errorf("jobs %v", l)
	}
	if b := list(out["blueprints"]); len(b) != 2 || b[0]["copy"] != false || b[0]["runs"] != nil || b[1]["quantity"] != 2.0 || b[1]["runs"] != 5.0 {
		t.Errorf("blueprints %v", b)
	}
	for which, n := range map[string]int{"finished": 1, "all": 3} {
		if out := c.ok("get_corp_industry", map[string]any{"jobs": which}); len(list(out["jobs"])) != n {
			t.Errorf("%s: %v", which, out["jobs"])
		}
	}
	if _, e := c.call("get_corp_industry", map[string]any{"jobs": "x"}); e == "" {
		t.Error("no error")
	}
}

func TestCorpMarket(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Trader", "Accountant")
	order := func(id int64, typeID int32, buy bool, price, escrow float64, n int64) esidata.CorpOrder {
		return esidata.CorpOrder{Division: 3, IssuedBy: 50, Order: esidata.Order{ID: id, TypeID: typeID, IsBuy: buy, Price: price, Escrow: escrow, VolumeRemain: n, VolumeTotal: n, Issued: t0, Duration: 90, LocationID: stationID}}
	}
	c.corpDoc(1, "corp_orders", []esidata.CorpOrder{order(1, tritanium, false, 6, 0, 10), order(2, raven, true, 100, 40, 1)}, t0)
	trade := func(id int64, buy bool, n int64) store.Record {
		return corpRecord(id, t0.AddDate(0, 0, -1), esidata.Transaction{ID: id, Date: t0, TypeID: tritanium, Quantity: n, UnitPrice: 2, IsBuy: buy})
	}
	c.corpRecords(1, "corp_transactions", "corp_transactions_1", t0, trade(1, true, 5), trade(2, false, 3))
	c.corpRecords(1, "corp_transactions", "corp_transactions_4", t0, trade(3, false, 1))
	done := t0.AddDate(0, 0, -2)
	contract := func(id int64, status string, age int, completed *time.Time) store.Record {
		at := t0.AddDate(0, 0, -age)
		return corpRecord(id, at, esidata.Contract{ID: id, Type: "item_exchange", Status: status, Title: "T\u202eitle", IssuerID: 50, IssuerCorporationID: ourCorp, Issued: at, Expires: t0.AddDate(0, 0, 5), Completed: completed, StartLocationID: stationID, EndLocationID: stationID})
	}
	c.corpRecords(1, "corp_contracts", "corp_contracts", t0, contract(1, "finished", 60, &done), contract(2, "outstanding", 3, nil), contract(3, "finished", 60, nil), contract(4, "outstanding", 100, nil))
	c.corpDoc(1, "corp_contracts", []int64{1, 2}, t0)
	c.corpRecords(1, "corp_contracts", "corp_contract_items", t0, corpRecord(2, t0, esidata.ContractItems{Items: []esidata.ContractItem{{TypeID: raven, Quantity: 1, Included: true}, {TypeID: tritanium, Quantity: 9}}}))
	out := c.ok("get_corp_market_and_contracts", nil)
	clean(t, out)
	if out["sell_orders_value"] != 60.0 || out["buy_orders_escrow"] != 40.0 || out["spent"] != 10.0 || out["earned"] != 8.0 || len(list(out["trades"])) != 1 {
		t.Errorf("%v", out)
	}
	if o := list(out["open_orders"]); len(o) != 2 || o[0]["side"] != "buy" || o[1]["location"] != "Jita IV - Moon 4" || o[1]["wallet_division"] != 3.0 || o[1]["issued_by"] != "Anna" {
		t.Errorf("orders %v", o)
	}
	k := list(out["contracts"])
	if len(k) != 2 || k[0]["status"] != "outstanding" || k[0]["title"] != "Title" || k[0]["to"] != nil || k[1]["status"] != "finished" {
		t.Fatalf("contracts %v", k)
	}
	if i := list(k[0]["items"]); len(i) != 2 || i[0]["item"] != "Raven" || i[0]["wanted"] != nil || i[1]["wanted"] != true {
		t.Errorf("items %v", i)
	}
	if out := c.ok("get_corp_market_and_contracts", map[string]any{"filter": "raven"}); len(list(out["open_orders"])) != 1 || len(list(out["contracts"])) != 1 || out["earned"] != 0.0 {
		t.Errorf("filtered %v", out)
	}
}

func TestCorpMembers(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	ago := func(days int) *time.Time { v := t0.AddDate(0, 0, -days); return &v }
	c.corpDoc(1, "corp_members", []int64{50, 51, 52}, t0)
	c.corpDoc(1, "corp_member_tracking", []esidata.CorpMember{{CharacterID: 50, Logon: ago(3), Logoff: ago(2)}, {CharacterID: 51, Logon: ago(45), Logoff: ago(46)}, {CharacterID: 52, Logon: ago(200)}, {CharacterID: 999, Logon: ago(1)}}, t0)
	c.corpDoc(1, "corp_titles", []esidata.CorpTitle{{ID: 1, Name: "Quarter\u202emaster"}}, t0)
	c.corpDoc(1, "corp_member_titles", []esidata.CorpMemberTitles{{CharacterID: 51, Titles: []int64{1, 4}}}, t0)
	c.corpDoc(1, "corp_member_roles", []esidata.CorpMemberRoles{{CharacterID: 50, Roles: []string{"Director", "Trader"}}, {CharacterID: 52, Roles: []string{"Hangar_Take_1"}}}, t0)
	names := func(args map[string]any) string {
		out := c.ok("get_corp_members", args)
		clean(t, out)
		if out["members"] != 3.0 || out["online_in_last_7_days"] != 1.0 || out["online_in_last_30_days"] != 1.0 {
			t.Errorf("%v: %v", args, out)
		}
		s := ""
		for _, m := range list(out["list"]) {
			s += m["name"].(string) + " "
		}
		return s
	}
	for want, args := range map[string]map[string]any{"Anna Ben Cat ": nil, "Cat Ben ": {"inactive_days": 45}, "Ben ": {"title": "quarterm"}, "Cat ": {"role": "hangar_take"}, "Anna ": {"role": "director"}, "": {"name": "zz"}} {
		if got := names(args); got != want {
			t.Errorf("%v: %q, want %q", args, got, want)
		}
	}
	if l := list(c.ok("get_corp_members", map[string]any{"limit": 1})["list"]); len(l) != 1 || l[0]["days_away"] != 2.0 || fmt.Sprint(l[0]["roles"]) != "[Director]" {
		t.Errorf("%v", l)
	}
}

func TestCorpMining(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	must(t, c.ref.ReplaceRefData(ctx, "b2", []store.RefType{{ID: corpOre, Name: "Zeolites"}, {ID: tritanium, Name: "Tritanium"}}, nil))
	c.m.averages = map[int32]float64{corpOre: 10, tritanium: 1}
	x := func(hours int) esidata.CorpExtraction {
		return esidata.CorpExtraction{StructureID: corpDrill, MoonID: int64(100 + hours), Arrives: t0.Add(time.Duration(hours) * time.Hour), Decays: t0.Add(time.Duration(hours+3) * time.Hour)}
	}
	c.corpDoc(1, "corp_extractions", []esidata.CorpExtraction{x(50), x(-1), x(-9)}, t0)
	m := func(id int64, age int, who, corp int64, typeID int32, n int64) store.Record {
		at := t0.AddDate(0, 0, -age)
		return corpRecord(id, at, esidata.CorpMined{ObserverID: corpDrill, CharacterID: who, CorporationID: corp, Day: at.Format(time.DateOnly), TypeID: typeID, Quantity: n})
	}
	c.corpRecords(1, "corp_mining", "corp_mining", t0, m(1, 1, 50, ourCorp, corpOre, 100), m(2, 2, 50, ourCorp, tritanium, 50), m(3, 2, 51, otherCorp, corpOre, 200), m(4, 90, 50, ourCorp, corpOre, 1000))
	c.f.names[otherCorp] = store.Name{Name: "Guests"}
	out := c.ok("get_corp_mining", nil)
	clean(t, out)
	if e := list(out["extractions"]); len(e) != 2 || e[0]["moon"] != "moon 99" || e[0]["ready"] != true || e[1]["ready"] != false || e[1]["structure"] != "Perimeter - Drill" {
		t.Errorf("extractions %v", e)
	}
	l := list(out["miners"])
	if out["value"] != 3050.0 || out["quantity"] != 350.0 || len(l) != 2 || l[0]["miner"] != "Ben" || l[0]["corporation"] != "Guests" || l[1]["value"] != 1050.0 || l[1]["corporation"] != nil || l[1]["last_day"] != "2026-12-21" {
		t.Errorf("%v", out)
	}
	if o := list(l[1]["ores"]); len(o) != 2 || o[0]["ore"] != "Zeolites" || o[0]["quantity"] != 100.0 {
		t.Errorf("ores %v", o)
	}
	if out := c.ok("get_corp_mining", map[string]any{"miner": "ann", "days": 100}); out["quantity"] != 1150.0 {
		t.Errorf("one miner %v", out)
	}
}

func TestCorpKills(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	kill := func(id int64, age int, victimCorp int64) store.Record {
		k := esidata.CorpKill{ID: id, Time: t0.AddDate(0, 0, -age), SystemID: jitaID, AttackerCount: 5, Attackers: []esidata.CorpAttacker{{CharacterID: 50, CorporationID: ourCorp}, {CharacterID: stranger, FinalBlow: true}}}
		k.Victim.CharacterID, k.Victim.CorporationID, k.Victim.ShipTypeID = 51, victimCorp, raven
		k.Victim.Items = []esidata.CorpKillItem{{TypeID: vault, Dropped: 1, Items: []esidata.CorpKillItem{{TypeID: tritanium, Destroyed: 10}}}, {TypeID: ravenBP, Dropped: 1, Singleton: 2}}
		return corpRecord(id, k.Time, k)
	}
	c.corpRecords(1, "corp_kills", "corp_kills", t0, kill(1, 1, otherCorp), kill(2, 2, ourCorp), kill(3, 99, ourCorp))
	out := c.ok("get_corp_kills", nil)
	clean(t, out)
	const value = 2e8 + 1e4 + 50
	l := list(out["list"])
	if out["kills"] != 1.0 || out["losses"] != 1.0 || out["isk_destroyed"] != value || out["isk_lost"] != value || len(l) != 2 {
		t.Fatalf("%v", out)
	}
	if l[0]["kind"] != "kill" || l[0]["ship"] != "Raven" || l[0]["victim"] != "Ben" || l[0]["final_blow"] != "Some Trader" || fmt.Sprint(l[0]["our_pilots"]) != "[Anna]" || l[0]["attackers"] != 5.0 || l[0]["system"] != "Jita" {
		t.Errorf("%v", l[0])
	}
	for _, x := range []struct {
		args map[string]any
		n    int
	}{{map[string]any{"only": "losses", "days": 365}, 2}, {map[string]any{"only": "Kills"}, 1}, {map[string]any{"filter": "anna"}, 2}, {map[string]any{"filter": "nobody"}, 0}, {map[string]any{"limit": 1}, 1}} {
		if out := c.ok("get_corp_kills", x.args); len(list(out["list"])) != x.n {
			t.Errorf("%v: %v", x.args, out)
		}
	}
	if _, e := c.call("get_corp_kills", map[string]any{"only": "x"}); e == "" {
		t.Error("no error")
	}
}

// Big data that is not due yet is not fetched for a question, and EVE is asked
// with one character only.
func TestCorp_AsksSparingly(t *testing.T) {
	c := corpSetup(t)
	c.corpChar(1, "Zed", ourCorp, t0, "Director")
	c.corpChar(2, "Abe", ourCorp, t0, "Director")
	c.corpDoc(1, "corp_assets", esidata.Assets{}, t0.Add(-2*time.Hour))
	count := func(tool, endpoint string) (n int) {
		c.f.asked = nil
		c.ok(tool, nil)
		for _, a := range c.f.asked {
			if a == endpoint {
				n++
			}
		}
		return n
	}
	if n := count("search_corp_assets", "corp_assets"); n != 0 {
		t.Errorf("assets asked for %d times before their time", n)
	}
	if n := count("get_corp_wallets", "corp_wallets"); n != 1 {
		t.Errorf("wallets asked for %d times", n)
	}
	c.corpDoc(1, "corp_assets", esidata.Assets{}, t0.Add(-7*time.Hour))
	if n := count("search_corp_assets", "corp_assets"); n != 1 {
		t.Errorf("old assets asked for %d times", n)
	}
}
