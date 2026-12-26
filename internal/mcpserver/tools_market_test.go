package mcpserver

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

// marketToolNames are the tools of tools_market.go that TestPublic_ToolSet expects.
var marketToolNames = []string{"get_market_history", "compare_markets", "find_arbitrage"}

// marketCalls are calls that work, for TestIsolation_Tools.
var marketCalls = map[string]map[string]any{
	"get_market_history": {"items": "Rifter"}, "compare_markets": {"items": "Rifter"}, "find_arbitrage": {"items": "Rifter", "to": "Dodixie"},
	"find_industry_facilities": {"system": "Jita"},
}

const (
	forge      = 10000002
	sinq       = 10000032
	dodixieID  = 30002659
	fricoure   = 30002734
	between    = 30002700
	lowsec     = 30002701
	dodixieHub = 60011866
	fricLab    = 60000001
	betweenFac = 60000002
	lowFac     = 60000003
	market2    = 60000004
)

func sellAt(place, system int64, price float64, n int64) market.Order {
	return market.Order{Location: place, System: system, Price: price, Remain: n, Min: 1, Range: market.RangeRegion}
}

func buyAt(place, system int64, price float64, n int64, reach int) market.Order {
	return market.Order{Buy: true, Location: place, System: system, Price: price, Remain: n, Min: 1, Range: reach}
}

// traders is factory with a map: Dodixie - between - Fricoure - lowsec, and Jita
// next to Dodixie.
func traders(t *testing.T) *caller {
	c := factory(t)
	var d store.RefData
	for _, id := range []int32{tritanium, pyerite, rifter, rifterBP, wolf, wolfBP, plate, plateBP, carbide, gas, 3380, shipSkill} {
		y, ok, err := c.ref.TypeByID(ctx, id)
		must(t, err)
		if !ok {
			t.Fatalf("no type %d", id)
		}
		y.MarketGroup = 1
		switch id {
		case rifter, wolf:
			y.CategoryID = 6
		case plateBP: // not on the market
			y.MarketGroup = 0
		}
		d.Types = append(d.Types, y)
	}
	skills, err := c.ref.RefSkills(ctx)
	must(t, err)
	for _, k := range skills {
		d.Skills = append(d.Skills, k)
	}
	made, err := c.ref.Blueprints(ctx, []int32{rifterBP, wolfBP, plateBP})
	must(t, err)
	d.Blueprints = append(d.Blueprints, store.RefBlueprint{ID: rifterBP, Activity: "research_material", Seconds: 2100}, store.RefBlueprint{ID: rifterBP, Activity: "research_time", Seconds: 1050})
	for _, b := range made {
		d.Blueprints = append(d.Blueprints, b)
	}
	d.Blueprints = append(d.Blueprints, store.RefBlueprint{ID: rifterBP, Activity: "invention", Products: []store.RefProduct{{TypeID: wolfBP, Quantity: 1, Probability: .3}}})
	d.Regions = []store.RefRegion{{ID: forge, Name: "The Forge"}, {ID: sinq, Name: "Sinq Laison"}, {ID: 10000043, Name: "Domain"}}
	d.Systems = []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9, RegionID: forge}, {ID: perimeter, Name: "Perimeter", Security: .9, RegionID: forge},
		{ID: dodixieID, Name: "Dodixie", Security: .9, RegionID: sinq}, {ID: fricoure, Name: "Fricoure", Security: .8, RegionID: sinq},
		{ID: between, Name: "Between", Security: .5, RegionID: sinq}, {ID: lowsec, Name: "Low\u202e", Security: .4, RegionID: sinq}}
	for _, g := range [][2]int64{{jitaID, dodixieID}, {dodixieID, between}, {between, fricoure}, {fricoure, lowsec}} {
		d.Gates = append(d.Gates, store.RefGate{From: g[0], To: g[1]}, store.RefGate{From: g[1], To: g[0]})
	}
	d.Stations = []store.RefStation{{ID: dodixieHub, SystemID: dodixieID, Name: "Dodixie IX - Moon 20 - Federation Navy Assembly Plant", Market: true, Factory: true},
		{ID: fricLab, SystemID: fricoure, Name: "Fricoure I - Lab", Laboratory: true}, {ID: betweenFac, SystemID: between, Name: "Between I - Factory", Factory: true},
		{ID: lowFac, SystemID: lowsec, Name: "Low I - Factory", Factory: true, Laboratory: true}, {ID: market2, SystemID: fricoure, Name: "Fricoure II - Market", Market: true}}
	must(t, c.ref.ReplaceRef(ctx, "m1", d))
	c.m.indices[between], c.m.indices[fricoure], c.m.indices[lowsec] = market.CostIndex{Manufacturing: .02, Material: .0123}, market.CostIndex{Manufacturing: .03, Material: .01, Invention: .04}, market.CostIndex{Manufacturing: .001}
	c.m.facilities = map[int64]market.Facility{dodixieHub: {System: dodixieID}, fricLab: {System: fricoure}, betweenFac: {System: between}}
	c.m.orders = map[int64]map[int32][]market.Order{
		sinq: {
			rifter: {sellAt(citadel, between, 5.5e5, 1), sellAt(dodixieHub, dodixieID, 7e5, 2), sellAt(dodixieHub, dodixieID, 7e5, 1), sellAt(dodixieHub, dodixieID, 8e5, 10), sellAt(market2, fricoure, 9e5, 4),
				buyAt(market2, fricoure, 6e5, 5, 2), buyAt(market2, fricoure, 5.9e5, 5, 1), buyAt(dodixieHub, dodixieID, 5e5, 3, market.RangeStation)},
			tritanium: {sellAt(market2, fricoure, 4, 100)},
			wolf:      {},
		},
		forge: {
			tritanium: {sellAt(jitaStation, jitaID, 5, 1e9)}, pyerite: {sellAt(jitaStation, jitaID, 10, 1e9)}, rifter: {sellAt(jitaStation, jitaID, 4e5, 3), sellAt(jitaStation, jitaID, 5e5, 100)},
			plate: {sellAt(jitaStation, jitaID, 2000, 1e9)}, wolf: {sellAt(jitaStation, jitaID, 3e7, 5)}, rifterBP: {sellAt(jitaStation, jitaID, 2.5e6, 9)},
		},
	}
	c.m.histories = map[int64]map[int32]market.History{sinq: {rifter: traded30(6.5e5, 100), wolf: {}}, forge: {rifter: traded30(4.5e5, 1000), tritanium: traded30(5, 1e9), wolf: traded30(3e7, 2)}}
	return c
}

// traded30 is a history of 30 equal days, the last of them the last there is.
func traded30(price float64, n int64) (h market.History) {
	last := market.LastDay(t0)
	for i := range 30 {
		h.Days = append(h.Days, market.Day{Date: last.AddDate(0, 0, i-29), Average: price, Highest: price * 1.1, Lowest: price * .9, Volume: n, Orders: 3})
	}
	h.Updated, h.Expires = t0.Add(-time.Hour), t0.Add(23*time.Hour)
	return h
}

func TestPrices_Places(t *testing.T) {
	c := traders(t)
	c.m.averages = map[int32]float64{rifter: 5e5}
	ask := func(args map[string]any) (map[string]any, map[string]any) {
		t.Helper()
		args["items"] = "Rifter 4"
		out := c.ok("get_prices", args)
		clean(t, out)
		return out, list(out["prices"])[0]
	}
	// The hub, by every way to name it.
	for _, args := range []map[string]any{{"market_hub": "dodixie"}, {"station": "Dodixie IX - Moon 20 - Federation Navy Assembly Plant"}, {"station": "60011866"}, {"station": "dodixie ix", "region": "Sinq Laison", "system": "Dodixie"}} {
		out, p := ask(args)
		if dig(out, "place", "scope") != "station" || dig(out, "place", "system") != "Dodixie" || dig(out, "place", "region_id") != float64(sinq) {
			t.Errorf("%v: place %v", args, out["place"])
		}
		if p["lowest_sell"] != 7e5 || p["highest_buy"] != 5e5 || p["sell_available"] != 13.0 || p["buy_wanted"] != 3.0 || p["sell_orders"] != 3.0 || p["buy_orders"] != 1.0 {
			t.Errorf("%v: %v", args, p)
		}
		// Three at 700000 and one at 800000.
		if b := p["purchase"].(map[string]any); b["cost"] != 2.9e6 || b["orders_used"] != 3.0 || b["highest_price"] != 8e5 || b["average_price"] != 725000.0 || b["quantity_short"] != nil {
			t.Errorf("%v: purchase %v", args, b)
		}
		if l := list(p["cheapest_sell_orders"]); len(l) != 2 || l[0]["quantity"] != 3.0 || l[0]["system"] != "Dodixie" || !strings.HasPrefix(l[0]["station"].(string), "Dodixie IX") {
			t.Errorf("%v: orders %v", args, l)
		}
		// Fricoure is 2 jumps away: the order at 600000 reaches Dodixie.
		if dig(p, "higher_buy_in_reach", "price") != 6e5 || dig(p, "higher_buy_in_reach", "system") != "Fricoure" {
			t.Errorf("%v: in reach %v", args, p["higher_buy_in_reach"])
		}
		if dig(p, "whole_region", "lowest_sell") != 5.5e5 || dig(p, "whole_region", "cheapest", "station") != "player structure 1000000000001" {
			t.Errorf("%v: region %v", args, p["whole_region"])
		}
		if p["jita_sell"] != nil || dig(out, "totals", "jita_sell") != nil || dig(out, "totals", "purchase_cost") != 2.9e6 || dig(out, "totals", "lowest_sell") != 2.8e6 {
			t.Errorf("%v: Jita where nobody asked for it: %v", args, out)
		}
		if p["prices_from"] != "2026-12-22T11:59:00Z" || p["prices_until"] != "2026-12-22T12:04:00Z" {
			t.Errorf("%v: times %v %v", args, p["prices_from"], p["prices_until"])
		}
	}
	for _, args := range []map[string]any{{"region": "sinq laison"}, {"region": "10000032"}, {"region": "Dodixie"}} {
		out, p := ask(args)
		if dig(out, "place", "scope") != "region" || dig(out, "place", "name") != "Sinq Laison" || p["lowest_sell"] != 5.5e5 || p["highest_buy"] != 6e5 || p["sell_available"] != 18.0 || p["whole_region"] != nil {
			t.Errorf("%v: %v", args, out)
		}
	}
	out, p := ask(map[string]any{"system": "between"})
	if dig(out, "place", "scope") != "system" || p["sell_available"] != 1.0 || dig(p, "purchase", "quantity_short") != 3.0 || dig(out, "totals", "not_enough_on_offer") != 1.0 {
		t.Errorf("system %v", out)
	}
	if out, p = ask(map[string]any{"station": "1000000000001", "system": "Between"}); dig(out, "place", "scope") != "structure" || p["lowest_sell"] != 5.5e5 {
		t.Errorf("structure %v", out)
	}
	if out, p = ask(map[string]any{}); dig(out, "place", "name") != jitaHub().name || p["jita_sell"] != 4e5 || p["lowest_sell"] != 4e5 || dig(p, "purchase", "cost") != 1.7e6 {
		t.Errorf("default %v", out)
	}

	// Nothing there, and no answer: never Jita's.
	c.m.regions = nil
	out = c.ok("get_prices", map[string]any{"items": "Wolf, Plate, Pyerite", "market_hub": "Dodixie"})
	l := list(out["prices"])
	if w := row(l, "Wolf"); w["lowest_sell"] != nil || w["no_answer"] != nil || w["sell_orders"] != 0.0 || w["purchase"] != nil {
		t.Errorf("nobody sells it: %v", w)
	}
	if y := row(l, "Pyerite"); y["no_answer"] != true || y["lowest_sell"] != nil {
		t.Errorf("no answer: %v", y)
	}
	if !slices.Equal(c.m.regions, []int64{sinq}) || !strings.Contains(fmt.Sprint(out["notes"]), "1 items in Dodixie") {
		t.Errorf("asked about %v, notes %v", c.m.regions, out["notes"])
	}
	for want, args := range map[string]map[string]any{"no region": {"region": "Nowhere"}, "no solar system": {"system": "Nowhere"}, "no station": {"station": "Nowhere"}, "unknown market_hub": {"market_hub": "Perimeter"},
		"not in The Forge": {"region": "The Forge", "station": "dodixie ix"}, "not in the system": {"system": "Fricoure", "station": "Dodixie"}, "either market_hub": {"market_hub": "Jita", "region": "Domain"},
		"several stations": {"station": "Fricoure"}, "its system or region": {"station": "1000000000009"}} {
		args["items"] = "Rifter"
		if _, e := c.call("get_prices", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q, want %q", args, e, want)
		}
	}
}

func TestBuysAt(t *testing.T) {
	here := marketPlace{scope: inStation, system: 1, spot: 10}
	jumps := map[int64]int{1: 0, 2: 3}
	for _, tc := range []struct {
		system int64
		reach  int
		want   bool
	}{{1, market.RangeStation, false}, {1, market.RangeSystem, true}, {2, market.RangeSystem, false}, {2, 2, false}, {2, 3, true}, {3, 40, false}, {3, market.RangeRegion, true}} {
		if got := buysAt(market.Order{System: tc.system, Location: 11, Range: tc.reach}, here, jumps); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}

func TestPlace_Text(t *testing.T) {
	c := traders(t)
	d := &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, now: func() time.Time { return t0 }}
	for text, want := range map[string]string{"": "station Jita", " HEK ": "station Hek", "Dodixie": "station Dodixie", "system: Dodixie": "system Dodixie", "region:Dodixie": "region Sinq Laison", "Domain": "region Domain",
		"Fricoure": "system Fricoure", "30002734": "system Fricoure", "10000043": "region Domain", "station:Between I": "station Between I - Factory", "60000002": "station Between I - Factory"} {
		p, err := d.place(ctx, text)
		if got := p.scope + " " + (map[bool]string{true: p.hub, false: p.name})[p.hub != ""]; err != nil || got != want {
			t.Errorf("%q: %s %v, want %s", text, got, err, want)
		}
	}
	// The hubs in the code are those of the reference data.
	for _, h := range hubs {
		if s, _ := c.ref.Stations(ctx, []int64{h.spot}); len(s) == 1 && (s[h.spot].Name != h.name || s[h.spot].SystemID != h.system) {
			t.Errorf("%s: %v", h.hub, s)
		}
	}
}

func TestMarketHistory(t *testing.T) {
	c := traders(t)
	out := c.ok("get_market_history", map[string]any{"items": "Rifter, Wolf, Pyerite", "market": "Dodixie", "days": 2})
	l := list(out["items"])
	r := row(l, "Rifter")
	p := list(r["periods"])
	if out["region"] != "Sinq Laison" || out["last_day"] != "2026-12-21" || len(p) != 3 || p[1]["average_price"] != 6.5e5 || p[1]["daily_volume"] != 100.0 || p[1]["price_trend_percent"] != 0.0 || p[2]["daily_volume"] != 33.33 || p[2]["days_traded"] != 30.0 {
		t.Errorf("%v", out)
	}
	if days := list(r["days"]); len(days) != 2 || days[1]["date"] != "2026-12-21" {
		t.Errorf("days %v", days)
	}
	if w := list(row(l, "Wolf")["periods"]); len(w) != 3 || w[1]["volume"] != 0.0 || w[1]["average_price"] != nil {
		t.Errorf("never traded %v", w)
	}
	if y := row(l, "Pyerite"); y["no_answer"] != true || len(list(y["periods"])) != 0 || !strings.Contains(fmt.Sprint(out["notes"]), "single stations") {
		t.Errorf("no answer %v, %v", y, out["notes"])
	}
	if _, e := c.call("get_market_history", map[string]any{"items": "Rifter", "days": 91}); !strings.Contains(e, "days must") {
		t.Errorf("%q", e)
	}
}

func TestCompareMarkets(t *testing.T) {
	c := traders(t)
	out := c.ok("compare_markets", map[string]any{"items": "Rifter 4", "markets": "Jita, Dodixie, region:Sinq Laison, jita"})
	r := list(out["items"])[0]
	m := list(r["markets"])
	if len(m) != 3 || len(list(out["markets"])) != 3 {
		t.Fatalf("%v", out)
	}
	if dig(m[0], "purchase", "cost") != 1.7e6 || m[0]["days_of_supply"] != .1 || m[1]["spread_percent"] != 28.6 || m[1]["daily_volume_of_region"] != 100.0 || m[1]["liquidity"] != "low" || m[2]["lowest_sell"] != 5.5e5 {
		t.Errorf("%v", m)
	}
	if r["cheapest_to_buy_at"] != jitaHub().name || r["highest_buy_order_at"] != "Sinq Laison" || r["sell_price_difference_percent"] != 75.0 {
		t.Errorf("%v", r)
	}
	// Those that do not answer are told apart from empty ones.
	out = c.ok("compare_markets", map[string]any{"items": "Rifter"})
	if m := list(list(out["items"])[0]["markets"]); len(m) != 5 || m[1]["no_answer"] != true || m[1]["liquidity"] != nil {
		t.Errorf("hubs %v", m)
	}
	if _, e := c.call("compare_markets", map[string]any{"items": "Rifter", "markets": "Jita, Atlantis"}); !strings.Contains(e, `"Atlantis"`) {
		t.Errorf("%q", e)
	}
	for want, p := range map[string]market.Period{"none": {}, "low": {Traded: 30, PerDay: 1, Average: 1e6}, "medium": {Traded: 20, PerDay: 1000, Average: 1e6}, "high": {Traded: 28, PerDay: 1000, Average: 1e6}} {
		if got := liquidity(p); got != want {
			t.Errorf("%+v: %s", p, got)
		}
	}
}

func TestFindArbitrage(t *testing.T) {
	c := traders(t)
	args := map[string]any{"to": "Dodixie", "items": "Rifter, Wolf", "sales_tax_percent": 4, "broker_fee_percent": 1, "haul_isk_per_m3": 10, "haul_percent_of_value": 1}
	out := c.ok("find_arbitrage", args)
	l := list(out["results"])
	if len(l) != 1 || out["without_profit"] != 1.0 || out["jumps"] != 1.0 {
		t.Fatalf("%v", out)
	}
	// 10% of 100 a day for 7 days is 70: 3 at 400000 and 67 at 500000, sold at their average of 650000, as less is paid than the 700000 asked. 2500 m3 each.
	for k, want := range map[string]any{"quantity": 70.0, "quantity_limited_by": "demand", "cost": 34.7e6, "fees": 45.5e6 * .05, "hauling_cost": 70*25000 + 347000., "profit": 45.5e6*.95 - 34.7e6 - 2097000, "m3": 175000.0} {
		if l[0][k] != want {
			t.Errorf("%s: %v, want %v", k, l[0][k], want)
		}
	}
	// At once: only 3 are wanted there, for 500000, which pays for those at 400000.
	args["sell_to"] = "buy"
	if l := list(c.ok("find_arbitrage", args)["results"]); len(l) != 1 || l[0]["quantity"] != 3.0 || l[0]["fees"] != 60000.0 || l[0]["profit"] != 1.5e6*.96-1.2e6-75000-12000 {
		t.Errorf("to buyers %v", l)
	}
	delete(args, "sell_to")
	for limit, a := range map[string][2]any{"budget": {"budget_isk", 1.8e6}, "cargo": {"cargo_m3", 10000}} {
		args[a[0].(string)] = a[1]
		if l := list(c.ok("find_arbitrage", args)["results"]); l[0]["quantity"] != 4.0 || l[0]["quantity_limited_by"] != limit {
			t.Errorf("%s: %v", limit, l)
		}
		delete(args, a[0].(string))
	}
	// Without a list everything is searched; the other way round nothing is worth it.
	delete(args, "items")
	if out := c.ok("find_arbitrage", args); len(list(out["results"])) != 1 || out["items_checked"] != 1.0 {
		t.Errorf("searched %v", out)
	}
	if out := c.ok("find_arbitrage", map[string]any{"from": "Dodixie", "to": "Jita"}); len(list(out["results"])) != 0 {
		t.Errorf("back %v", out)
	}
	c.m.loading = true
	for want, args := range map[string]map[string]any{"still being read": {"to": "Dodixie"}, "same place": {"to": "Jita"}, "say where": {"to": " "}, "sell_to": {"to": "Hek", "sell_to": "x"}, "from 0 to 100": {"to": "Hek", "market_share_percent": 101}} {
		if _, e := c.call("find_arbitrage", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// One absurd offer is no market.
func TestFindArbitrage_OddPrice(t *testing.T) {
	c := traders(t)
	c.m.orders[sinq][rifter] = []market.Order{sellAt(dodixieHub, dodixieID, 9e9, 1)}
	l := list(c.ok("find_arbitrage", map[string]any{"to": "Dodixie", "items": "Rifter"})["results"])
	if len(l) != 1 || l[0]["sell_price"] != 6.5e5 || len(l[0]["warnings"].([]any)) != 1 {
		t.Errorf("%v", l)
	}
}

func TestBlueprintProfits_Places(t *testing.T) {
	c := traders(t)
	c.doc(1, "blueprints", []esidata.Blueprint{ownRifter})
	out := c.ok("blueprint_profits", map[string]any{"system": "Fricoure", "sell_products_in": "Dodixie", "haul_isk_per_m3": 100})
	r := list(out["results"])[0]
	// Bought in Jita: 288000 x 5 + 54000 x 10, 3420 m3; ten Rifters of 2500 m3. The index is 3%.
	for k, want := range map[string]any{"materials_cost": 1.98e6, "revenue": 7e6, "job_cost": 136300.0, "hauling_cost": 342000.0 + 2.5e6, "daily_volume_of_region": 100.0, "days_of_trade": .1} {
		if r[k] != want {
			t.Errorf("%s: %v, want %v", k, r[k], want)
		}
	}
	if dig(out, "jobs_run_in", "system") != "Fricoure" || dig(out, "jobs_run_in", "manufacturing_index_percent") != 3.0 || dig(out, "materials_bought_in", "system") != "Jita" || dig(out, "products_sold_in", "region") != "Sinq Laison" {
		t.Errorf("places %v", out)
	}
	// What is not on offer is told, not guessed from Jita.
	c.m.orders[sinq][pyerite] = []market.Order{sellAt(dodixieHub, dodixieID, 20, 1000), sellAt(dodixieHub, dodixieID, 30, 1000)}
	c.m.orders[sinq][tritanium] = []market.Order{sellAt(dodixieHub, dodixieID, 6, 1e9)}
	r = list(c.ok("blueprint_profits", map[string]any{"buy_materials_in": "Dodixie", "product_at": "buy", "sell_products_in": "Dodixie"})["results"])[0]
	if r["materials_cost"] != 288000.*6+20000+53000*30 || fmt.Sprint(r["not_enough_on_offer"]) != "[Pyerite]" || r["unsold"] != 7.0 || r["revenue"] != 1.5e6 || r["hauling_cost"] != nil {
		t.Errorf("little on offer %v", r)
	}
	if out := c.ok("blueprint_profits", map[string]any{"items": "Wolf", "sell_products_in": "Dodixie", "me": 4, "te": 10}); len(list(out["results"])) != 0 || fmt.Sprint(out["without_price"]) != "[Wolf]" {
		t.Errorf("nobody sells it there: %v", out)
	}
	if r := list(c.ok("blueprint_profits", map[string]any{"items": "Wolf", "me": 4, "te": 10})["results"])[0]; r["me"] != 4.0 || r["te"] != 10.0 {
		t.Errorf("assumed %v", r)
	}
	p := c.ok("build_plan", map[string]any{"item": "Rifter", "quantity": 10, "system": "Fricoure", "sell_products_in": "Dodixie", "haul_isk_per_m3": 100})
	if dig(p, "sums", "hauling") != 2842000.0 || dig(p, "products_sold_in", "name") != hubs["dodixie"].name {
		t.Errorf("plan %v", p)
	}
	for want, args := range map[string]map[string]any{"no station": {"buy_materials_in": "Atlantis"}, "me must": {"me": 11}, "negative": {"haul_isk_per_m3": -1}} {
		if _, e := c.call("blueprint_profits", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

func TestFindManufacturing(t *testing.T) {
	c := traders(t)
	args := map[string]any{"system": "Fricoure", "sell_products_in": "Dodixie", "slots": 2, "job_hours": 10, "sales_tax_percent": 4, "broker_fee_percent": 1}
	out := c.ok("find_manufacturing", args)
	l := list(out["results"])
	// The Rifter; the Wolf needs invention and plates have no blueprint on the market.
	if len(l) != 1 || l[0]["item"] != "Rifter" || l[0]["blueprint"] != "sold on the market" || l[0]["blueprint_price"] != 2.5e6 || out["considered"] != 1.0 {
		t.Fatalf("%v", out)
	}
	if s := fmt.Sprint(out["left_out"]); !strings.Contains(s, "1: they need invention") || !strings.Contains(s, "1: their blueprint is not sold") {
		t.Errorf("left out %v", s)
	}
	// 6000 s x .8 x .85 = 4080 s: 8 runs in 10 hours. ME 0: 32000 x 5 + 6000 x 10 a run. Value 188000 a run, 7.25%.
	// It counts at the 650000 it is traded at, not at the 700000 asked for.
	each := 6.5e5*.95 - 220000 - 13630
	perDay := 86400. / 4080
	for k, want := range map[string]float64{"runs": 8, "revenue": 5.2e6, "profit": 8 * each, "profit_each": each, "made_per_slot_per_day": perDay, "sellable_per_day": 10, "slots_supported": 10 / perDay, "slots_used": 1, "profit_per_month": each * 300} {
		if got := l[0][k].(float64); got < want-.01 || got > want+.01 {
			t.Errorf("%s: %v, want %v", k, got, want)
		}
	}
	if l[0]["research_days_to_me_10"] != 102.2 || l[0]["research_days_to_te_20"] != 51.1 {
		t.Errorf("research %v %v", l[0]["research_days_to_me_10"], l[0]["research_days_to_te_20"])
	}
	if l[0]["blueprint_payback_days"] != math.Ceil(2.5e6/(each*10)) {
		t.Errorf("%v", l[0]["blueprint_payback_days"])
	}
	// With more demand it takes more slots, but the original still runs one job.
	r := foundOut{PerSlotDay: 10, Sellable: 40, SlotsUsed: 4, BlueprintPrice: 1e4}
	if r.Profit, r.Quantity = 100, 1; r.payback() != 10 || r.paybackOfAll() != 10 {
		t.Error(r.payback(), r.paybackOfAll())
	}
	if r.Sellable, r.SlotsUsed = 11, 2; r.payback() != 10 || r.paybackOfAll() != 19 {
		t.Error(r.payback(), r.paybackOfAll())
	}
	args["target_isk_per_month"] = 1e8
	p := c.ok("find_manufacturing", args)["plan"].(map[string]any)
	if p["target_reached"] != true || p["slots_needed_for_target"] != 1.0 || len(list(p["use"])) != 1 {
		t.Errorf("plan %v", p)
	}
	args["target_isk_per_month"] = 2.7e9
	if p := c.ok("find_manufacturing", args)["plan"].(map[string]any); p["target_reached"] != false || p["slots_needed_for_target"] != nil {
		t.Errorf("out of reach %v", p)
	}
	delete(args, "target_isk_per_month")
	for arg, v := range map[string]any{"min_slots_supported": 10, "min_daily_volume": 101, "min_margin_percent": 1000, "owned_only": true, "filter": "ammunition"} {
		args[arg] = v
		if out := c.ok("find_manufacturing", args); len(list(out["results"])) != 0 || out["plan"] != nil {
			t.Errorf("%s: %v", arg, out["results"])
		}
		delete(args, arg)
	}
	// While the whole region is read the averages do.
	c.m.loading = true
	if out := c.ok("find_manufacturing", args); len(list(out["results"])) != 1 || !strings.Contains(fmt.Sprint(out["notes"]), "still being read") {
		t.Errorf("loading %v", out)
	}
	c.m.loading = false
	// Invented ones at Jita, with an own blueprint for the other.
	c.doc(1, "blueprints", []esidata.Blueprint{ownRifter})
	out = c.ok("find_manufacturing", map[string]any{"include_invented": true, "filter": "Ships", "trained_only": false})
	if l := list(out["results"]); len(l) != 2 || row(l, "Wolf")["blueprint"] != "from invention" || row(l, "Rifter")["blueprint"] != "owned" || row(l, "Rifter")["me"] != 10.0 || !strings.Contains(fmt.Sprint(out["assumptions"]), "8 manufacturing slots") {
		t.Errorf("invented %v", out)
	}
	if out := c.ok("find_manufacturing", map[string]any{"include_invented": true, "trained_only": true}); row(list(out["results"]), "Wolf") != nil {
		t.Errorf("nobody can build a Wolf: %v", out)
	}
	// Between is in high security and has a factory; the cheapest is in low security.
	args["max_jumps"] = 5
	if out := c.ok("find_manufacturing", args); dig(out, "jobs_run_in", "system") != "Between" {
		t.Errorf("cheapest %v", out["jobs_run_in"])
	}
	for want, args := range map[string]map[string]any{"sort_by": {"sort_by": "luck"}, "slots must": {"slots": -1}, "max_jumps": {"max_jumps": 16}, "no NPC station": {"system": "Perimeter", "max_jumps": 1}} {
		if _, e := c.call("find_manufacturing", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// A blueprint that can be on the market but that nobody sells is no
// opportunity: faction blueprints are such.
func TestFindManufacturing_BlueprintNotForSale(t *testing.T) {
	c := traders(t)
	args := map[string]any{"sell_products_in": "Dodixie", "materials_at": "sell"}
	c.m.orders[forge][rifterBP], c.m.orders[sinq][rifterBP] = nil, nil
	if out := c.ok("find_manufacturing", args); len(list(out["results"])) != 0 || !strings.Contains(fmt.Sprint(out["left_out"]), "1: nobody sells their blueprint") {
		t.Errorf("not for sale: %v", out)
	}
	// Where products are sold will do as well.
	c.m.orders[sinq][rifterBP] = []market.Order{sellAt(market2, fricoure, 3e6, 1)}
	if l := list(c.ok("find_manufacturing", args)["results"]); len(l) != 1 || l[0]["blueprint_price"] != 3e6 {
		t.Errorf("for sale in the other region: %v", l)
	}
	delete(c.m.orders[sinq], rifterBP) // no answer
	if l := list(c.ok("find_manufacturing", args)["results"]); len(l) != 1 || !strings.HasPrefix(l[0]["blueprint"].(string), "unknown") || l[0]["blueprint_price"] != nil {
		t.Errorf("no answer: %v", l)
	}
	c.m.orders[sinq][rifterBP] = nil
	c.doc(1, "blueprints", []esidata.Blueprint{ownRifter})
	if l := list(c.ok("find_manufacturing", args)["results"]); len(l) != 1 || l[0]["blueprint"] != "owned" {
		t.Errorf("owned: %v", l)
	}
}

func TestShareSlots(t *testing.T) {
	made := func(name string, each, perSlot, sellable float64) foundOut {
		return foundOut{profitOut: profitOut{Item: name, Profit: each, Quantity: 1}, PerSlotDay: perSlot, Sellable: sellable}
	}
	// A slot of the first earns 100 a day until 15 are sold, of the second 60.
	found := []foundOut{made("A", 10, 10, 15), made("B", 6, 10, 1000)}
	p := shareSlots(found, 3, 30*250)
	if p.Month != 30*220 || len(p.Use) != 2 || p.Use[0] != (sharedSlots{"A", 1, 300, 3000}) && p.Use[0].Item != "B" || *p.Reached || p.SlotsNeeded == nil || *p.SlotsNeeded != 4 {
		t.Errorf("%+v", p)
	}
	if p.Most != 30*(150+6000) {
		t.Errorf("most %v", p.Most)
	}
}

func TestFindFacilities(t *testing.T) {
	c := traders(t)
	must(t, c.st.PutNames(ctx, []store.Name{{ID: citadel, Name: "My\u202e Yard", Category: "structure", SystemID: between}, {ID: stationID, Name: "Jita", Category: "station"}}))
	out := c.ok("find_industry_facilities", map[string]any{"system": "fricoure", "jumps": 1})
	clean(t, out)
	l := list(out["systems"])
	if len(l) != 3 || l[0]["system"] != "Fricoure" || l[0]["jumps"] != 0.0 || l[0]["security"] != .8 || dig(l[0], "cost_index_percent", "material_efficiency_research") != 1.0 || dig(l[0], "cost_index_percent", "invention") != 4.0 {
		t.Fatalf("%v", out)
	}
	f := list(l[0]["facilities"])
	if len(f) != 1 || f[0]["services"] != "verified" || fmt.Sprint(f[0]["activities"]) != "[material_efficiency_research time_efficiency_research blueprint_copying invention]" || f[0]["facility_tax_percent"] != .25 {
		t.Errorf("lab %v", f)
	}
	b := list(l[1]["facilities"])
	if len(b) != 2 || b[1]["name"] != "My Yard" || b[1]["services"] != "unknown" || len(b[1]["activities"].([]any)) != 0 || b[1]["facility_tax_percent"] != nil {
		t.Errorf("structure %v", b)
	}
	if x := list(l[2]["facilities"]); x[0]["services"] != "unconfirmed" {
		t.Errorf("not on EVE's list %v", x)
	}
	if !strings.Contains(fmt.Sprint(out["notes"]), "not in EVE's public data") {
		t.Errorf("notes %v", out["notes"])
	}
	out = c.ok("find_industry_facilities", map[string]any{"system": "Fricoure", "activity": "research", "high_sec_only": true, "jumps": 5})
	if l := list(out["systems"]); len(l) != 2 || l[0]["system"] != "Fricoure" || list(l[1]["facilities"])[0]["services"] != "unknown" {
		t.Errorf("research %v", l)
	}
	if out := c.ok("find_industry_facilities", map[string]any{"system": "Fricoure", "limit": 1}); len(list(out["systems"])) != 1 || out["omitted"] != 4.0 {
		t.Errorf("limit %v", out)
	}
	for want, args := range map[string]map[string]any{"no solar system": {"system": "Nowhere"}, "jumps must": {"system": "Jita", "jumps": 16}, "activity must": {"system": "Jita", "activity": "cooking"}, "high security itself": {"system": "30002701", "high_sec_only": true}} {
		if _, e := c.call("find_industry_facilities", args); !strings.Contains(e, want) {
			t.Errorf("%v: %q", args, e)
		}
	}
}

// The services of an own corporation's structure are known.
func TestFindFacilities_OwnCorporation(t *testing.T) {
	c := corpSetup(t)
	d := store.RefData{Regions: []store.RefRegion{{ID: forge, Name: "The Forge"}}, Systems: []store.RefSystem{{ID: jitaID, Name: "Jita", Security: .9, RegionID: forge}},
		Types: []store.RefType{{ID: 35825, Name: "Raitaru"}}}
	must(t, c.ref.ReplaceRef(ctx, "f", d))
	c.corpChar(1, "Alt", ourCorp, t0, "Station_Manager")
	c.corpDoc(1, "corp_structures", []esidata.CorpStructure{{ID: 5, Name: "Works", TypeID: 35825, SystemID: jitaID, Services: []esidata.CorpStructureService{
		{Name: "Manufacturing (Standard)", State: "online"}, {Name: "Blueprint Copying", State: "offline"}, {Name: "Clone Bay", State: "online"}}}}, t0)
	out := c.ok("find_industry_facilities", map[string]any{"system": "Jita"})
	l := list(out["systems"])
	if len(l) != 1 {
		t.Fatalf("%v", out)
	}
	f := list(l[0]["facilities"])[0]
	if f["services"] != "verified" || f["kind"] != "own_corporation_structure" || fmt.Sprint(f["activities"]) != "[manufacturing]" || fmt.Sprint(f["offline"]) != "[Blueprint Copying]" || !strings.Contains(f["bonuses"].(string), "1% less material, 15% less time, 3% off") {
		t.Errorf("%v", f)
	}
	must(t, c.st.SetOptions(ctx, 1, nil, store.Synced{}))
	if b, _ := json.Marshal(c.ok("find_industry_facilities", map[string]any{"system": "Jita"})); strings.Contains(string(b), "Works") {
		t.Errorf("shown without the option %s: %s", perms.Corporation, b)
	}
}
