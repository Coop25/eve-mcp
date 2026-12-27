package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/industry"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

// kindsOf are the kinds of an answer by name.
func kindsOf(out opportunitiesOut) map[string]kindOut {
	m := map[string]kindOut{}
	for _, k := range out.Kinds {
		m[k.Kind] = k
	}
	return m
}

func foundOf(out opportunitiesOut, kind string) *opportunity {
	if i := slices.IndexFunc(out.Results, func(o opportunity) bool { return o.Kind == kind }); i >= 0 {
		return &out.Results[i]
	}
	return nil
}

// wealthy is traders with ISK in the wallet and something to sell.
func wealthy(t *testing.T) *caller {
	c := traders(t)
	c.synced(1, "wallet")
	c.doc(1, "wallet", 1e9)
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 5, TypeID: rifter, Quantity: 4, LocationID: jitaStation, LocationType: "station", LocationFlag: "Hangar"},
		{ItemID: 6, TypeID: plate, Quantity: 5000, LocationID: jitaStation, LocationType: "station", LocationFlag: "Hangar"}}})
	c.m.orders[forge][plate] = append(c.m.orders[forge][plate], buyAt(jitaStation, jitaID, 1950, 1e6, 1))
	c.m.histories[forge][plate] = traded30(2000, 1e6)
	return c
}

func (c *caller) scan(limit time.Duration, in opportunitiesIn) opportunitiesOut {
	c.t.Helper()
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := c.d.findOpportunities(cctx, in)
	must(c.t, err)
	if cctx.Err() != nil {
		c.t.Error("the answer came after the end of the call")
	}
	return out
}

// The request that failed in v0.2.6 with "internal error": when EVE was slow,
// the last lookup in the server's own database ran on the time that EVE had
// used up. Whatever does not answer in time, there must be an answer.
func TestOpportunities_SlowMarket(t *testing.T) {
	for _, slow := range []string{"snapshot", "history", "orders", "snapshot history orders"} {
		t.Run(slow, func(t *testing.T) {
			c := wealthy(t) // before the others: opening the first databases at once is a race in the SQLite library
			t.Parallel()
			c.m.stall = func(what string, _ int64) bool { return strings.Contains(slow, what) }
			cctx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			r, err := c.d.findManufacturing(cctx, findIn{Trained: true, costsIn: costsIn{System: "Fricoure"}})
			if err != nil || cctx.Err() != nil {
				t.Fatalf("find_manufacturing: %v, %v", err, cctx.Err())
			}
			if slow == "snapshot" && len(r.Results) == 0 { // only ranks
				t.Errorf("no results without the snapshot: %v", r.LeftOut)
			}
			if slow != "snapshot" && (len(r.Results) != 0 || r.NoAnswer == 0) {
				t.Errorf("%d results, %d without an answer", len(r.Results), r.NoAnswer)
			}
			out := c.scan(time.Second, opportunitiesIn{Activities: "manufacturing", System: "Fricoure", Limit: 3})
			k := kindsOf(out)[manufacturing]
			if want := map[bool]string{true: kindOK, false: kindMissing}[slow == "snapshot"]; k.State != want || want == kindMissing && !strings.Contains(k.Reason, "does not mean that nothing earns") {
				t.Errorf("%+v", k)
			}
			if p := out.Providers[0]; p.Provider != "eve_market" || (p.State == kindOK) != (slow == "snapshot") {
				t.Errorf("%+v", p)
			}
		})
	}
}

func TestOpportunities_Kinds(t *testing.T) {
	c := wealthy(t)
	all := opportunitiesIn{System: "Fricoure", To: "Dodixie"}
	for _, kind := range []string{manufacturing, "trading", "selling"} {
		in := all
		in.Activities, in.Limit = kind, 3
		out := c.scan(callTimeout, in)
		if k := out.Kinds; len(k) != 1 || k[0].Kind != kind || k[0].State != kindOK || k[0].Reason != "" || k[0].Found == 0 || len(out.Results) != min(3, k[0].Found) {
			t.Errorf("%s: %+v, %d results", kind, k, len(out.Results))
		}
	}
	out := c.scan(callTimeout, all)
	k := kindsOf(out)
	if len(out.Kinds) != len(opportunityKinds) || k[manufacturing].State != kindOK || k["trading"].State != kindOK || k["selling"].State != kindOK || k[mining].State != kindInput || k[reactions].State != kindUnable {
		t.Errorf("%+v", out.Kinds)
	}
	for _, o := range out.Results {
		if o.Profit <= 0 || o.Capital < 0 || o.Affordable && o.InBudget != o.PerDay {
			t.Errorf("%+v", o)
		}
	}
	if s := strings.Join(out.Notes, " "); !strings.Contains(s, "estimates") {
		t.Error(s)
	}
}

func TestOpportunities_Mining(t *testing.T) {
	c := miners(t)
	in := opportunitiesIn{Activities: "mining", Hours: 2}
	// Neither a fit nor an ore, and none saved.
	if k := c.scan(callTimeout, in).Kinds[0]; k.State != kindInput || !strings.Contains(k.Reason, "give mining_fit") {
		t.Errorf("%+v", k)
	}
	in.MiningFit = "[Digger, x]\nLaser\n"
	if k := c.scan(callTimeout, in).Kinds[0]; k.State != kindInput || !strings.Contains(k.Reason, "give ore") {
		t.Errorf("%+v", k)
	}
	in.Ore = "Veldspar"
	named := c.scan(callTimeout, in)
	if o := foundOf(named, mining); o == nil || o.PerHour == nil || o.PerDay != 2**o.PerHour || !strings.Contains(o.What, "3 characters") {
		t.Fatalf("%+v %+v", o, named.Kinds)
	}
	// The ledger tells the ore, and the saved fits the ship.
	c.synced(1, "mining")
	c.record(1, "mining", 1, t0.AddDate(0, 0, -1), esidata.Mined{Date: t0.AddDate(0, 0, -1).Format(time.DateOnly), SystemID: jitaID, TypeID: veldspar, Quantity: 1000})
	in.Ore = ""
	if o := foundOf(c.scan(callTimeout, in), mining); o == nil || o.PerDay != foundOf(named, mining).PerDay {
		t.Errorf("%+v", o)
	}
	old := miningShips
	miningShips = append(slices.Clone(old), "Digger")
	defer func() { miningShips = old }()
	c.put(1, "fittings", `[{"fitting_id":1,"name":"Mine","description":"","ship_type_id":1,"items":[{"flag":"HiSlot0","quantity":1,"type_id":2}]}]`)
	in.MiningFit = ""
	if o := foundOf(c.scan(callTimeout, in), mining); o == nil || o.PerDay != foundOf(named, mining).PerDay {
		t.Errorf("%+v", o)
	}
	// Who can't fly it is told so.
	c.put(1, "implants", `[]`)
	if k := c.scan(callTimeout, opportunitiesIn{Activities: "mining", Characters: "Zed", MiningFit: "[Digger, Hard]\nLaser\n", Ore: "Veldspar"}).Kinds[0]; k.State != kindUnable || !strings.Contains(k.Reason, "Zed") {
		t.Errorf("%+v", k)
	}
	// An ore nobody buys is no failure of the source, no answer is one.
	c.m.jita = nil
	in = opportunitiesIn{Activities: "mining", MiningFit: "[Digger, x]\nLaser\n", Ore: "Veldspar"}
	if k := c.scan(callTimeout, in).Kinds[0]; k.State != kindMissing {
		t.Errorf("%+v", k)
	}
}

func TestOpportunities_Reactions(t *testing.T) {
	c := factory(t)
	c.synced(1, "wallet")
	c.doc(1, "wallet", 1e9)
	c.maker(1, "Zed", store.SkillRow{SkillID: 45746, ActiveLevel: 1}, store.SkillRow{SkillID: skillMassReactions, ActiveLevel: 2})
	var d store.RefData
	for _, id := range []int32{carbide, carbideBP, gas} {
		y, _, err := c.ref.TypeByID(ctx, id)
		must(t, err)
		y.MarketGroup = 1
		d.Types = append(d.Types, y)
	}
	made, err := c.ref.Blueprints(ctx, []int32{carbideBP})
	must(t, err)
	b := made[carbideBP]
	b.Skills = map[int32]int{45746: 1}
	d.Blueprints = []store.RefBlueprint{b}
	d.Regions = []store.RefRegion{{ID: forge, Name: "The Forge"}}
	d.Systems = []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9, RegionID: forge}, {ID: lowsec, Name: "Low", Security: .4, RegionID: forge}}
	must(t, c.ref.ReplaceRef(ctx, "r1", d))
	c.m.histories = map[int64]map[int32]market.History{forge: {carbide: traded30(30, 1e7)}}
	c.m.orders = map[int64]map[int32][]market.Order{forge: {carbide: {sellAt(jitaStation, jitaID, 30, 1e9)}, gas: {sellAt(jitaStation, jitaID, 20, 1e9)}}}
	out := c.scan(callTimeout, opportunitiesIn{Activities: "reactions", System: "Low"})
	o := foundOf(out, reactions)
	if o == nil || o.Risk != riskUnknown || !strings.Contains(strings.Join(o.Needs, " "), "refinery") || !strings.HasPrefix(o.Details, "3 slots") {
		t.Fatalf("%+v %+v", o, out.Kinds)
	}
	if o := foundOf(c.scan(callTimeout, opportunitiesIn{Activities: "reactions", System: "Jita"}), reactions); o == nil || !strings.Contains(strings.Join(o.Needs, " "), "high security") {
		t.Errorf("%+v", o)
	}
}

// A new user: no goals, blueprints, skills, assets or wallet.
func TestOpportunities_NothingKnown(t *testing.T) {
	c := traders(t)
	must(t, c.st.DeleteCharacter(ctx, 1))
	seedChar(t, c.st, 7, "Newbie")
	out := c.scan(callTimeout, opportunitiesIn{})
	k := kindsOf(out)
	if out.Budget != 0 || k[manufacturing].State != kindUnable || !strings.Contains(k[manufacturing].Reason, "skills") || k["trading"].State != kindInput || !strings.Contains(k["trading"].Reason, "no ISK") ||
		k["selling"].State != kindInput || k[mining].State != kindInput || !strings.Contains(strings.Join(out.Notes, " "), "no wallet is known") {
		t.Errorf("%v %+v\n%v", out.Budget, out.Kinds, out.Notes)
	}
	for _, r := range out.Kinds {
		if r.State == kindFailed || r.Reference != "" || r.Reason == "" {
			t.Errorf("%+v", r)
		}
	}
}

func TestOpportunities_Capital(t *testing.T) {
	c := wealthy(t)
	c.doc(1, "wallet", 1.5e6)
	in := opportunitiesIn{Activities: "manufacturing,trading", To: "Dodixie", System: "Fricoure"}
	out := c.scan(callTimeout, in)
	o := foundOf(out, manufacturing)
	if o == nil || o.Affordable || o.InBudget >= o.PerDay || o.InBudget <= 0 {
		t.Errorf("%+v", o)
	}
	if x := foundOf(out, "trading"); x == nil || !x.Affordable || x.Capital > 1.5e6 {
		t.Errorf("%+v", x)
	}
	// Materials owned need not be bought.
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 5, TypeID: tritanium, Quantity: 1e12, LocationID: jitaStation, LocationType: "station", LocationFlag: "Hangar"}}})
	with := foundOf(c.scan(callTimeout, in), manufacturing)
	if with.Stock <= 0 || with.Capital+with.Stock-o.Capital > 1 || o.Capital-with.Capital-with.Stock > 1 || with.Profit != o.Profit {
		t.Errorf("with stock %+v\nwithout %+v", with, o)
	}
	// And hauling costs.
	in.HaulPerM3 = 5
	if h := foundOf(c.scan(callTimeout, in), manufacturing); h == nil || h.Profit >= with.Profit {
		t.Errorf("%+v", h)
	}
}

func TestOpportunities_Slots(t *testing.T) {
	c := wealthy(t)
	in := opportunitiesIn{Activities: "manufacturing"}
	jobs := func(id int64, n int) {
		var l []esidata.IndustryJob
		for i := range n {
			l = append(l, esidata.IndustryJob{ID: int64(i), ActivityID: 1, Status: "active", EndDate: t0.Add(time.Hour)})
		}
		c.doc(id, "industry_jobs", l)
	}
	slots := func() string {
		out := c.scan(callTimeout, in)
		for _, a := range out.Assumptions {
			if _, s, ok := strings.Cut(a, "manufacturing: "); ok && strings.Contains(s, "slots are free") {
				return strings.SplitN(s, " slots", 2)[0] + fmt.Sprint(foundOf(out, manufacturing).Needs)
			}
		}
		return ""
	}
	const bp = "[the blueprint: sold on the market]"
	jobs(1, 3)
	if s := slots(); s != "5 of 8"+bp {
		t.Error(s)
	}
	// Abe's slots are of no use for what only Zed can make.
	mass := store.SkillRow{SkillID: skillMassProduction, ActiveLevel: 1, TrainedLevel: 1}
	c.maker(2, "Abe", mass)
	jobs(2, 0)
	jobs(1, 8)
	if s := slots(); !strings.Contains(s, "2 of 10[a free slot: all 8 of those who can") {
		t.Error(s)
	}
	jobs(1, 7)
	one := foundOf(c.scan(callTimeout, in), manufacturing)
	if !strings.HasPrefix(one.Details, "1 slot,") {
		t.Error(one.Details)
	}
	c.maker(2, "Abe", mass, store.SkillRow{SkillID: industry.SkillIndustry, ActiveLevel: 1, TrainedLevel: 1})
	jobs(2, 0)
	if x := foundOf(c.scan(callTimeout, in), manufacturing); !strings.HasPrefix(x.Details, "3 slots,") || x.PerDay <= one.PerDay {
		t.Errorf("%+v", x)
	}
}

func TestOpportunities_Threats(t *testing.T) {
	c := wealthy(t)
	in := opportunitiesIn{Activities: "manufacturing,trading", To: "Dodixie", System: "Fricoure"}
	c.i.err = errors.New("status 503")
	out := c.scan(callTimeout, in)
	if k := kindsOf(out); k["trading"].State != kindOK || k[manufacturing].State != kindOK || foundOf(out, manufacturing).Lost != nil {
		t.Errorf("%+v", out.Kinds)
	}
	if o := foundOf(out, "trading"); o.Risk == riskLower {
		t.Errorf("%+v", o)
	}
	if s := strings.Join(out.Notes, " "); !strings.Contains(s, "destroyed lately is not known") {
		t.Error(s)
	}
	if len(out.Providers) != 3 || out.Providers[1].Provider != intel.ThreatServer {
		t.Errorf("%+v", out.Providers)
	}
	// Ships lost are a hint, which changes no number.
	c.i.err = nil
	x := threat(0, 1, 2)
	x.RecentKills = []intel.RecentKill{{ID: 1, ShipTypeID: rifter}, {ID: 2, ShipTypeID: rifter}, {ID: 3, ShipTypeID: wolf}}
	c.i.threats = map[int64]intel.Threat{jitaID: x}
	was, now := foundOf(out, manufacturing), foundOf(c.scan(callTimeout, in), manufacturing)
	if now.Lost == nil || *now.Lost != 2 || now.Score != was.Score || now.Profit != was.Profit {
		t.Errorf("%+v", now)
	}
}

// One kind that fails, by a panic even, leaves the others.
func TestOpportunities_PartFails(t *testing.T) {
	c := wealthy(t)
	var logs bytes.Buffer
	c.d.log = slog.New(slog.NewTextHandler(&logs, nil))
	c.d.ref = brokenRef{c.ref}
	out := c.scan(callTimeout, opportunitiesIn{Activities: "manufacturing,trading,selling", To: "Dodixie"})
	k := kindsOf(out)
	if k["trading"].State != kindFailed || k["trading"].Reference == "" || k[manufacturing].State != kindOK || k["selling"].State != kindOK || len(out.Results) < 2 {
		t.Fatalf("%+v", out.Kinds)
	}
	if b, _ := json.Marshal(out); strings.Contains(string(b), "secret") {
		t.Errorf("the cause got out: %s", b)
	}
	if s := logs.String(); !strings.Contains(s, "secret") || !strings.Contains(s, "reference="+k["trading"].Reference) {
		t.Error(s)
	}
}

// brokenRef panics when asked for the stargates, which only a trade needs.
type brokenRef struct{ RefData }

func (brokenRef) Gates(context.Context) (map[int64][]int64, error) { panic("secret table is gone") }

func TestOpportunities_Markets(t *testing.T) {
	c := wealthy(t)
	in := opportunitiesIn{Activities: "manufacturing"}
	jita := foundOf(c.scan(callTimeout, in), manufacturing)
	in.SellIn = "Dodixie"
	out := c.scan(callTimeout, in)
	other := foundOf(out, manufacturing)
	if jita == nil || other == nil || jita.Profit == other.Profit {
		t.Errorf("Jita %+v\nDodixie %+v", jita, other)
	}
	// Only what is said for one market is missing for it.
	in = opportunitiesIn{Activities: "manufacturing,trading", To: "Dodixie"}
	c.m.stall = func(_ string, region int64) bool { return region == sinq }
	k := kindsOf(c.scan(time.Second, in))
	if k[manufacturing].State != kindOK || k["trading"].State != kindMissing && k["trading"].State != kindLate {
		t.Errorf("%+v", k)
	}
	if _, e := c.call("find_opportunities", map[string]any{"sell_in": "Nowhere"}); e == "" {
		t.Error("an unknown market was taken")
	}
}

func TestOpportunities_Goal(t *testing.T) {
	c := wealthy(t)
	c.ok("set_goals", map[string]any{"monthly_income_goal_isk": 1e9, "risk_tolerance": "low"})
	for _, o := range c.scan(callTimeout, opportunitiesIn{Activities: "manufacturing"}).Results {
		if o.Goal == nil || *o.Goal != *percent(o.InBudget * 30 / 1e9) {
			t.Errorf("%+v", o)
		}
	}
}

// Whatever another user owns changes nothing.
func TestOpportunities_OtherUsers(t *testing.T) {
	e := newEndpoint(t)
	ask := func() string { return e.request(call("find_opportunities", nil)).Body.String() }
	before := ask()
	if strings.Contains(before, `"isError":true`) || !strings.Contains(before, "nothing_profitable") && !strings.Contains(before, "needs_input") {
		t.Fatal(before)
	}
	e.users.Character(e.users.B, 900000001, "Quorra")
	b := e.users.Of(e.users.B).Store
	must(t, b.PutDocument(ctx, 900000001, "", "wallet", 7e9, t0))
	must(t, b.PutSyncState(ctx, store.SyncState{CharacterID: 900000001, Endpoint: "wallet", LastOK: t0}))
	if after := ask(); after != before {
		t.Errorf("before %s\nafter %s", before, after)
	}
	if w := e.request(call("find_opportunities", nil), with(e.users.Token(e.users.B))); !strings.Contains(w.Body.String(), "7000000000") {
		t.Errorf("Bert does not see his own wallet, so nothing was tested: %s", w.Body)
	}
}

// The market is asked on goroutines of its own, where a panic would end the
// server.
func TestOpportunities_MarketPanics(t *testing.T) {
	for _, what := range []string{"orders", "history", "snapshot"} {
		c := wealthy(t)
		c.m.breaks = func(w string, region int64) bool { return w == what && region == sinq }
		out := c.scan(callTimeout, opportunitiesIn{Activities: "manufacturing,trading", To: "Dodixie"})
		if k := kindsOf(out); k["trading"].State != kindFailed || k[manufacturing].State != kindOK {
			t.Errorf("%s: %+v", what, out.Kinds)
		}
		_, e := c.call("find_arbitrage", map[string]any{"to": "Dodixie"})
		if !strings.Contains(e, "internal error") || strings.Contains(e, "secret") {
			t.Errorf("%s: %q", what, e)
		}
		if _, e := c.call("find_manufacturing", map[string]any{"sell_products_in": "Dodixie"}); !strings.Contains(e, "internal error") {
			t.Errorf("%s: %q", what, e)
		}
	}
}

// What EVE does not say about prices or trade is not taken for worthless goods.
func TestOpportunities_SellingOutages(t *testing.T) {
	in := opportunitiesIn{Activities: "selling"}
	for name, breaks := range map[string]func(*caller){
		"history": func(c *caller) { c.m.histories = nil },
		"orders":  func(c *caller) { c.m.orders[forge] = map[int32][]market.Order{} },
	} {
		c := wealthy(t)
		c.m.orders[forge][plate] = []market.Order{sellAt(jitaStation, jitaID, 2000, 1e9)} // no buyers
		if k := c.scan(callTimeout, in).Kinds[0]; k.State != kindOK {
			t.Fatalf("%+v", k)
		}
		breaks(c)
		if k := c.scan(callTimeout, in).Kinds[0]; k.State != kindMissing || k.NoAnswer == 0 {
			t.Errorf("%s: %+v", name, k)
		}
	}
}

// The name of a fit says nothing about what it mines, and what takes something
// else doesn't count.
func TestOpportunities_FitForOre(t *testing.T) {
	c := miners(t)
	must(t, c.ref.ReplaceRef(ctx, "ores", store.RefData{Types: []store.RefType{{ID: veldspar, Name: "Veldspar", CategoryID: 25, Volume: .1, Published: true},
		{ID: 5, Name: "Fullerite-C50", GroupID: groupHarvestableCloud, Volume: 1, Published: true}, {ID: 6, Name: "Blue Ice", GroupName: "Ice", CategoryID: 25, Volume: 1000, Published: true}}}))
	const mixed = "[Venture, x]\nMining Laser Upgrade I\n\nMiner I, Veldspar\nGas Cloud Scoop I\n\nMining Drone I x2\n"
	for _, x := range []struct {
		fit, ore string
		ok       bool
		without  string
	}{
		{"[Venture, Gas Cloud]\nMiner I\n", "Fullerite-C50", false, ""}, {"[Venture, Ice Harvester]\nMiner I\n", "Blue Ice", false, ""}, {"[Venture, Gas Cloud]\nMiner I\n", "Veldspar", true, ""},
		{mixed, "Fullerite-C50", true, "Miner I|Drone"}, {mixed, "Veldspar", true, "Gas"}, {mixed, "Blue Ice", false, ""}, {"[Procurer, x]\nIce Harvester I\nIce Harvester Upgrade I\n", "Veldspar", false, ""},
	} {
		text, ok, err := c.d.fitFor(ctx, x.fit, x.ore)
		must(t, err)
		if ok != x.ok || !strings.HasPrefix(text, "[") {
			t.Errorf("%q %s: %v %q", x.fit, x.ore, ok, text)
		}
		for _, no := range strings.Split(x.without, "|") {
			if no != "" && strings.Contains(text, no) {
				t.Errorf("%s: %q", x.ore, text)
			}
		}
	}
}

func TestOpportunities_ManyFits(t *testing.T) {
	c := miners(t)
	old := miningShips
	miningShips = []string{"Digger"}
	defer func() { miningShips = old }()
	var all []string
	for i := range 20 {
		all = append(all, fmt.Sprintf(`{"fitting_id":%d,"name":"Mine %d","description":"","ship_type_id":1,"items":[{"flag":"HiSlot0","quantity":1,"type_id":2}]}`, i, i))
	}
	c.put(1, "fittings", "["+strings.Join(all, ",")+"]")
	c.f.asked = nil
	fits, err := c.d.miningFits(ctx, "")
	must(t, err)
	if len(fits) != mostMiningFits || !strings.HasPrefix(fits[0], "[Digger, Mine 0]") || !strings.Contains(fits[0], "Laser") {
		t.Errorf("%q", fits)
	}
	if n := len(c.f.asked); n > 3 { // once for each character
		t.Errorf("the fits were read again and again: %d", n)
	}
	for _, f := range list(c.ok("get_fittings", nil)["fittings"]) {
		if f["eft"] != nil {
			t.Fatalf("the list has the texts too: %v", f)
		}
	}
}

func TestOpportunities_MarketNotAsked(t *testing.T) {
	c := wealthy(t)
	c.doc(1, "wallet", 0)
	state := func(kinds string) string {
		return c.scan(callTimeout, opportunitiesIn{Activities: kinds, To: "Dodixie"}).Providers[0].State
	}
	if s := state("trading,mining"); s != "not_asked_yet" {
		t.Error(s)
	}
	// Places that are the same are refused before anything is asked.
	if s := c.scan(callTimeout, opportunitiesIn{Activities: "trading", Budget: 1e9, From: "Jita", To: "Jita"}); s.Kinds[0].State != kindInput || s.Providers[0].State != "not_asked_yet" {
		t.Errorf("%+v %+v", s.Kinds, s.Providers)
	}
	if s := state("trading,manufacturing"); s != kindOK {
		t.Error(s)
	}
	c.m.breaks = func(string, int64) bool { return true }
	if s := state("manufacturing"); s != "unknown" {
		t.Error(s)
	}
}

// A value whose Error panics must not get past the recovery.
func TestSideBySide_NilError(t *testing.T) {
	defer func() {
		e, ok := recover().(panicError)
		if !ok || !strings.HasPrefix(string(e), "panic: ") || panicked(e) != error(e) {
			t.Errorf("%v", e)
		}
	}()
	sideBySide(func() { panic((*os.PathError)(nil)) }, func() {})
}

// The speed is that of those whose slots are free.
func TestOpportunities_SlowerPilot(t *testing.T) {
	c := wealthy(t)
	c.m.histories[forge][rifter] = traded30(4.5e5, 1e6) // the slots are what limits it
	jobs := func(id int64, n int) {
		var l []esidata.IndustryJob
		for i := range n {
			l = append(l, esidata.IndustryJob{ID: int64(i), ActivityID: 1, Status: "active", EndDate: t0.Add(time.Hour)})
		}
		c.doc(id, "industry_jobs", l)
	}
	perDay := func(who string) float64 {
		o := foundOf(c.scan(callTimeout, opportunitiesIn{Activities: "manufacturing", Characters: who}), manufacturing)
		if o == nil {
			t.Fatal("nothing found")
		}
		return o.PerDay
	}
	// One slot each; Zed is faster.
	c.maker(2, "Abe", store.SkillRow{SkillID: industry.SkillIndustry, ActiveLevel: 1, TrainedLevel: 1}, store.SkillRow{SkillID: industry.SkillAccounting, ActiveLevel: 5}, store.SkillRow{SkillID: industry.SkillBrokerRelations, ActiveLevel: 5})
	jobs(2, 0)
	jobs(1, 7)
	zed, abe := perDay("Zed"), perDay("Abe")
	near := func(a, b float64) bool { return math.Abs(a-b) < .03*b } // runs are whole
	if !near(perDay("all"), zed+abe) || zed < 1.05*abe {
		t.Errorf("Zed %v, Abe %v, both %v", zed, abe, perDay("all"))
	}
	jobs(1, 8)
	if x := perDay("all"); !near(x, abe) {
		t.Errorf("only Abe has a free slot: %v, want %v", x, abe)
	}
}

// Goods without an average price are judged by their orders.
func TestOpportunities_SellingUnpriced(t *testing.T) {
	for name, averages := range map[string]map[int32]float64{"none at all": nil, "not of it": {tritanium: 4, rifter: 1}} {
		c := wealthy(t)
		c.m.averages = averages
		out := c.scan(callTimeout, opportunitiesIn{Activities: "selling"})
		if o := foundOf(out, "selling"); o == nil || !strings.Contains(o.Details, "Plate") {
			t.Errorf("%s: %+v %+v", name, o, out.Kinds)
		}
		// What is worth little by its orders is left out all the same.
		c.m.orders[forge][plate] = []market.Order{sellAt(jitaStation, jitaID, 1, 1e9)}
		delete(c.m.orders[forge], rifter)
		c.m.orders[forge][rifter] = []market.Order{}
		if k := c.scan(callTimeout, opportunitiesIn{Activities: "selling"}).Kinds[0]; k.State != kindNothing {
			t.Errorf("%s: %+v", name, k)
		}
	}
}

// A kind that was late before it asked says nothing about the market.
func TestProviders_LateBeforeAsking(t *testing.T) {
	c := setup(t)
	asked := make([]atomic.Bool, 1)
	kinds := []kindOut{{Kind: manufacturing, State: kindLate}}
	if p := c.d.providers(kinds, asked)[0]; p.State != "not_asked_yet" || p.Problem != "" {
		t.Errorf("%+v", p)
	}
	asked[0].Store(true)
	if p := c.d.providers(kinds, asked)[0]; p.State != "failing" {
		t.Errorf("%+v", p)
	}
}

// More than are checked is no failure of EVE's.
func TestOpportunities_SellingLimit(t *testing.T) {
	c := wealthy(t)
	d := store.RefData{Regions: []store.RefRegion{{ID: forge, Name: "The Forge"}}, Systems: []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9, RegionID: forge}}}
	var a esidata.Assets
	orders := map[int32][]market.Order{}
	for i := range int32(mostSellChecked + 1) {
		id := 900 + i
		d.Types = append(d.Types, store.RefType{ID: id, Name: fmt.Sprintf("Oddity %d", i), CategoryID: 7, MarketGroup: 1, Published: true})
		a.Items = append(a.Items, esidata.Asset{ItemID: int64(id), TypeID: id, Quantity: 1, LocationID: jitaStation, LocationType: "station", LocationFlag: "Hangar"})
		orders[id] = []market.Order{sellAt(jitaStation, jitaID, 10, 5)}
	}
	must(t, c.ref.ReplaceRef(ctx, "odd", d))
	c.doc(1, "assets", a)
	c.m.orders[forge] = orders
	out := c.scan(callTimeout, opportunitiesIn{Activities: "selling"})
	if k := out.Kinds[0]; k.State != kindLimited || k.NoAnswer != 0 || !strings.Contains(k.Reason, "1 more") || out.Providers[0].State != kindOK {
		t.Errorf("%+v %+v", k, out.Providers)
	}
	// The last that is checked counts too, beyond what review_assets lists.
	c.m.averages = map[int32]float64{}
	for id := range orders {
		c.m.averages[id], orders[id] = 2e6, []market.Order{}
	}
	last := int32(900 + mostSellChecked - 1)
	orders[last] = []market.Order{sellAt(jitaStation, jitaID, 2e6, 5), buyAt(jitaStation, jitaID, 2e6, 5, 1)}
	out = c.scan(callTimeout, opportunitiesIn{Activities: "selling"})
	if o := foundOf(out, "selling"); o == nil || !strings.Contains(o.Details, fmt.Sprintf("Oddity %d", mostSellChecked-1)) {
		t.Errorf("%+v %+v", o, out.Kinds)
	}
}

// Most blueprints that EVE doesn't say are sold are faction ones nobody can
// buy, with the best margins of all: they must not push out what can be made.
func TestOpportunities_UnknownBlueprint(t *testing.T) {
	c := wealthy(t)
	c.m.histories[forge][rifter] = traded30(5e6, 1e6)
	c.m.orders[forge][rifter] = []market.Order{sellAt(jitaStation, jitaID, 5e6, 1000)}
	in := opportunitiesIn{Activities: "manufacturing,selling"}
	if out := c.scan(callTimeout, in); out.Results[0].Kind != manufacturing {
		t.Fatalf("the Rifter is not the best when its blueprint is sold: %+v", out.Results)
	}
	delete(c.m.orders[forge], rifterBP) // no answer
	for _, in.SortBy = range []string{"score", "isk_per_day", "return_on_capital"} {
		out := c.scan(callTimeout, in)
		last := out.Results[len(out.Results)-1]
		if len(out.Results) < 2 || last.Kind != manufacturing || !strings.Contains(fmt.Sprint(last.Needs), "unknown") || !strings.Contains(fmt.Sprint(out.Notes), "listed last") {
			t.Errorf("%s: %+v %v", in.SortBy, out.Results, out.Notes)
		}
	}
	in.Limit = 1
	if out := c.scan(callTimeout, in); len(out.Results) != 1 || out.Results[0].Kind != "selling" {
		t.Errorf("%+v", out.Results)
	}

	// The same among products, and no slots are planned for it.
	for _, sortBy := range []string{"month", "isk_per_hour", "margin"} {
		r, err := c.d.findManufacturing(ctx, findIn{Invented: true, SortBy: sortBy})
		must(t, err)
		if l := r.Results; len(l) != 2 || l[0].Item != "Wolf" || l[1].Item != "Rifter" || l[1].Month <= l[0].Month {
			t.Fatalf("%s: %+v", sortBy, l)
		}
		if r.Plan == nil || len(r.Plan.Use) != 1 || r.Plan.Use[0].Item != "Wolf" {
			t.Errorf("%+v", r.Plan)
		}
	}
	r, err := c.d.findManufacturing(ctx, findIn{})
	must(t, err)
	if len(r.Results) != 1 || r.Plan != nil {
		t.Errorf("only an unknown one: %+v, plan %+v", r.Results, r.Plan)
	}
}

// manyPrints is a user who can make 81 products and react one, all of the same
// gas. EVE only says of the last and cheapest product that its blueprint is sold.
func manyPrints(t *testing.T) *caller {
	c := factory(t)
	c.synced(1, "wallet")
	c.doc(1, "wallet", 1e9)
	made, err := c.ref.Blueprints(ctx, []int32{carbideBP})
	must(t, err)
	reaction := made[carbideBP]
	reaction.Skills = nil
	var d store.RefData
	for _, id := range []int32{carbide, carbideBP, gas} {
		y, _, err := c.ref.TypeByID(ctx, id)
		must(t, err)
		if y.MarketGroup = 1; id == carbide {
			y.Name = "Odd Carbide"
		}
		d.Types = append(d.Types, y)
	}
	histories := map[int32]market.History{carbide: traded30(300, 1e7)}
	orders := map[int32][]market.Order{carbide: {sellAt(jitaStation, jitaID, 300, 1e9)}, gas: {sellAt(jitaStation, jitaID, 20, 1e9)}}
	d.Blueprints = []store.RefBlueprint{reaction}
	for i := range int32(mostFigured + 1) {
		product, print, name, price := 900000+i, 910000+i, fmt.Sprintf("Thing %d", i), 1e6
		switch i {
		case 0:
			name = "Odd Thing"
		case mostFigured:
			name, price = "Sure Thing", 5e5
			orders[print] = []market.Order{sellAt(jitaStation, jitaID, 1e6, 1)}
		}
		d.Types = append(d.Types, store.RefType{ID: product, Name: name, CategoryID: 7, MarketGroup: 1, Published: true, Volume: 1}, store.RefType{ID: print, Name: name + " Blueprint", CategoryID: 9, MarketGroup: 1, Published: true, Volume: .01})
		d.Blueprints = append(d.Blueprints, store.RefBlueprint{ID: print, Activity: store.Manufacturing, Seconds: 6000, Materials: map[int32]int64{gas: 100}, Products: []store.RefProduct{{TypeID: product, Quantity: 1, Probability: 1}}})
		histories[product], orders[product] = traded30(price, 1000), []market.Order{sellAt(jitaStation, jitaID, price, 1000)}
	}
	d.Regions = []store.RefRegion{{ID: forge, Name: "The Forge"}}
	d.Systems = []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9, RegionID: forge}, {ID: lowsec, Name: "Low", Security: .4, RegionID: forge}}
	must(t, c.ref.ReplaceRef(ctx, "many", d))
	c.m.histories, c.m.orders = map[int64]map[int32]market.History{forge: histories}, map[int64]map[int32][]market.Order{forge: orders}
	return c
}

// Only so many are computed exactly: what can be made is among them.
func TestFindManufacturing_UnknownBlueprintsAtTheCap(t *testing.T) {
	r, err := manyPrints(t).d.findManufacturing(ctx, findIn{})
	must(t, err)
	if r.Considered != mostFigured+1 || r.Looked != mostFigured || len(r.Results) == 0 || r.Results[0].Item != "Sure Thing" {
		t.Errorf("%d considered, %d checked, first %+v, left out %v", r.Considered, r.Looked, r.Results[:min(1, len(r.Results))], r.LeftOut)
	}
}

// Kinds with equally many of them are both told: equal notes are joined.
func TestOpportunities_UnknownBlueprintsByKind(t *testing.T) {
	out := manyPrints(t).scan(callTimeout, opportunitiesIn{Activities: "manufacturing,reactions", Filter: "odd", System: "Low"})
	notes := strings.Join(out.Notes, "\n")
	if len(out.Results) != 2 || !strings.Contains(notes, "manufacturing: EVE did not say whether the blueprints of 1 products") || !strings.Contains(notes, "reactions: EVE did not say whether the blueprints of 1 products") {
		t.Errorf("%+v\n%s", out.Results, notes)
	}
}
