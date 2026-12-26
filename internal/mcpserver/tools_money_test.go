package mcpserver

import (
	"encoding/json"
	"errors"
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
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// moneyToolNames are the tools of tools_money.go that TestPublic_ToolSet expects.
var moneyToolNames = []string{"get_net_worth", "search_assets", "get_asset_summary", "get_wallet", "get_market_activity", "get_contracts", "get_prices"}

// moneyCalls are calls that work, for TestIsolation_Tools.
var moneyCalls = map[string]map[string]any{
	"get_net_worth": {}, "search_assets": {}, "get_asset_summary": {}, "get_wallet": {}, "get_market_activity": {}, "get_contracts": {},
	"get_prices": {"items": "Guardian"},
}

const (
	tritanium = 34
	raven     = 638
	vault     = 3465
	ravenBP   = 688
	capCharge = 263
	stationID = 60003760
	citadel   = 1_000_000_000_001
	hiddenOne = 1_000_000_000_002
	jitaID    = 30000142
	perimeter = 30000144
	stranger  = 555
)

// rich is a caller whose character 1 owns something of everything.
func rich(t *testing.T) *caller {
	c := setup(t)
	must(t, c.ref.ReplaceRef(ctx, "b1", store.RefData{Types: []store.RefType{
		{ID: tritanium, Name: "Tritanium", GroupName: "Mineral", Published: true}, {ID: raven, Name: "Raven", GroupName: "Battleship", CategoryID: 6, Published: true},
		{ID: vault, Name: "Large Secure Container", GroupName: "Secure Cargo Container", Published: true}, {ID: ravenBP, Name: "Raven Blueprint", GroupName: "Battleship Blueprint", Published: true},
		{ID: capCharge, Name: "Cap Booster 800", GroupName: "Capacitor Booster Charge", Published: true},
	}, Systems: []store.RefSystem{{ID: jitaID, Name: "Jita"}}, Planets: []store.RefPlanet{{ID: 40009080, SystemID: jitaID, Number: 3}},
		Moons: []store.RefMoon{{ID: 40009081, PlanetID: 40009080, Number: 1}}}))
	c.m.averages = map[int32]float64{tritanium: 5, raven: 2e8, vault: 1e4, ravenBP: 1e9, capCharge: 100}
	c.m.jita = map[int32]market.Quote{tritanium: {Buy: 4, Sell: 6, BuyVolume: 100, SellVolume: 200}, capCharge: {Buy: 90}}
	c.f.names = map[int64]store.Name{stationID: {Name: "Jita IV - Moon 4", Category: "station"}, citadel: {Name: "Tranquility\u202e Trading", Category: "structure", SystemID: perimeter},
		perimeter: {Name: "Perimeter", Category: "solar_system"}, jitaID: {Name: "Jita", Category: "solar_system"}, stranger: {Name: "Some\u200b Trader", Category: "character"},
		1: {Name: "Zed", Category: "character"}, 2: {Name: "Abe", Category: "character"}}
	c.owner(1, "Zed")
	yes := true
	c.doc(1, "wallet", 1000.0)
	c.doc(1, "assets", esidata.Assets{Names: map[int64]string{100: "Old\u200b Faithful", 101: "Loot"}, Items: []esidata.Asset{
		{ItemID: 100, TypeID: raven, Quantity: 1, LocationID: citadel, LocationFlag: "Hangar", LocationType: "item", Singleton: true},
		{ItemID: 101, TypeID: vault, Quantity: 1, LocationID: 100, LocationFlag: "Cargo", LocationType: "item", Singleton: true},
		{ItemID: 102, TypeID: tritanium, Quantity: 1000, LocationID: 101, LocationFlag: "Unlocked", LocationType: "item"},
		{ItemID: 103, TypeID: tritanium, Quantity: 500, LocationID: 101, LocationFlag: "Unlocked", LocationType: "item"},
		{ItemID: 104, TypeID: tritanium, Quantity: 10, LocationID: stationID, LocationFlag: "Hangar", LocationType: "station"},
		{ItemID: 105, TypeID: ravenBP, Quantity: 1, LocationID: hiddenOne, LocationFlag: "Hangar", LocationType: "item", Singleton: true, BlueprintCopy: &yes},
		{ItemID: 106, TypeID: tritanium, Quantity: 1, LocationID: 2004, LocationFlag: "AssetSafety", LocationType: "other"},
	}})
	c.doc(1, "orders", []esidata.Order{
		{ID: 1, TypeID: tritanium, Price: 7, VolumeRemain: 100, VolumeTotal: 200, Issued: t0.AddDate(0, 0, -1), Duration: 90, LocationID: stationID},
		{ID: 2, TypeID: tritanium, Price: 4, IsBuy: true, Escrow: 40, VolumeRemain: 10, VolumeTotal: 10, Issued: t0, Duration: 90, LocationID: stationID},
		{ID: 3, TypeID: raven, Price: 1e6, VolumeRemain: 1, VolumeTotal: 1, Issued: t0, Duration: 90, LocationID: stationID},
		{ID: 4, TypeID: capCharge, Price: 80, VolumeRemain: 1, IsBuy: true, VolumeTotal: 1, Issued: t0, Duration: 90, LocationID: stationID},
		{ID: 5, TypeID: tritanium, Price: 6, VolumeRemain: 1, VolumeTotal: 1, Issued: t0, Duration: 90, LocationID: hiddenOne},
	})
	c.doc(1, "contracts", []int64{1, 2, 3})
	done := t0.AddDate(0, 0, -1)
	contract := func(id int64, kind, status string, expires time.Time) esidata.Contract {
		return esidata.Contract{ID: id, Type: kind, Status: status, Availability: "public", IssuerID: 1, Issued: t0.AddDate(0, 0, -int(id)), Expires: expires, StartLocationID: stationID, EndLocationID: stationID, Price: 500}
	}
	sold := contract(3, "item_exchange", "finished", t0.AddDate(0, 0, 5))
	sold.AcceptorID, sold.Completed = stranger, &done
	bought := contract(4, "item_exchange", "outstanding", t0.AddDate(0, 0, 5))
	bought.IssuerID, bought.AssigneeID, bought.Title = stranger, 1, "Cheap\u202e stuff"
	c.records(1, "contract", contract(1, "item_exchange", "outstanding", t0.AddDate(0, 0, 5)), contract(2, "auction", "outstanding", t0.AddDate(0, 0, -1)), sold, bought)
	c.records(1, "contract_items", esidata.ContractItems{Items: []esidata.ContractItem{{TypeID: tritanium, Quantity: 20, Included: true}, {TypeID: ravenBP, Quantity: 1, RawQuantity: -2, Included: true}, {TypeID: raven, Quantity: 1}}})
	return c
}

// owner adds a character of which everything about money was synced at t0.
func (c *caller) owner(id int64, name string) {
	c.t.Helper()
	seedChar(c.t, c.st, id, name)
	for _, ep := range syncer.Endpoints {
		if ep.Group == syncer.GroupWealth {
			must(c.t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: ep.Name, LastOK: t0}))
		}
	}
}

func (c *caller) doc(id int64, name string, v any) {
	c.t.Helper()
	must(c.t, c.st.PutDocument(ctx, id, "", name, v, t0))
}

// records stores values under the IDs they carry, or 1.
func (c *caller) records(char int64, kind string, values ...any) {
	c.t.Helper()
	for _, v := range values {
		b, err := json.Marshal(v)
		must(c.t, err)
		r := store.Record{ID: 1, At: t0, Body: b}
		switch v := v.(type) {
		case esidata.Contract:
			r.ID, r.At = v.ID, v.Issued
		case esidata.JournalEntry:
			r.ID, r.At = v.ID, v.Date
		case esidata.Transaction:
			r.ID, r.At = v.ID, v.Date
		case esidata.Order:
			r.ID, r.At = v.ID, v.Issued.AddDate(0, 0, v.Duration)
		}
		_, err = c.st.PutRecords(ctx, char, "", kind, []store.Record{r})
		must(c.t, err)
	}
}

func (c *caller) worthOn(char int64, at time.Time, total float64) {
	c.t.Helper()
	b, _ := json.Marshal(esidata.NetWorth{Total: total})
	_, err := c.st.PutRecords(ctx, char, "", "net_worth", []store.Record{{ID: syncer.Day(at), At: at, Body: b}})
	must(c.t, err)
}

func clean(t *testing.T, out map[string]any) {
	t.Helper()
	b := fmt.Sprint(out)
	if strings.ContainsAny(b, "\u202e\u200b") {
		t.Errorf("not sanitized: %q", b)
	}
	if j, _ := json.Marshal(out); strings.Contains(string(j), "null") {
		t.Errorf("null in %s", j)
	}
}

func TestNetWorth(t *testing.T) {
	c := rich(t)
	// Abe has only just been added; Kim was never synced.
	c.owner(2, "Abe")
	c.doc(2, "wallet", 50.0)
	c.doc(2, "assets", esidata.Assets{})
	c.doc(2, "orders", []esidata.Order{})
	c.doc(2, "contracts", []int64{})
	seedChar(t, c.st, 3, "Kim")
	const assets, sell = 2e8 + 1e4 + 1511*5, 100*7 + 1e6 + 6
	const total = 1000 + assets + sell + 40 + 100
	c.worthOn(1, t0.AddDate(0, 0, -1), total-10)
	c.worthOn(1, t0.AddDate(0, 0, -8), total+70)
	out := c.ok("get_net_worth", map[string]any{"days": 3})
	clean(t, out)
	if out["total"] != total+50.0 || out["wallet"] != 1050.0 || out["assets"] != assets || out["sell_orders"] != sell || out["buy_order_escrow"] != 40.0 || out["contracts"] != 100.0 {
		t.Errorf("%v", out)
	}
	chars := list(out["characters"])
	if len(chars) != 2 || chars[0]["character"] != "Zed" || chars[0]["total"] != total || chars[1]["total"] != 50.0 {
		t.Fatalf("%v", chars)
	}
	if ch := chars[0]["change"].(map[string]any); len(ch) != 2 || ch["1d"] != 10.0 || ch["7d"] != -70.0 {
		t.Errorf("change %v", ch)
	}
	if out["change"] != nil {
		t.Errorf("a change of all without Abe's: %v", out["change"])
	}
	h := list(out["history"])
	if len(h) != 2 || h[0]["date"] != "2026-12-21" || h[0]["total"] != total-10 || h[0]["characters"] != 1.0 || h[1]["date"] != "2026-12-22" {
		t.Errorf("history %v", h)
	}
	notes := fmt.Sprint(out["notes"])
	if !strings.Contains(notes, "Kim") || !strings.Contains(notes, "1 open contracts of Zed") || !strings.Contains(fmt.Sprint(out["not_counted"]), "blueprint copies") {
		t.Errorf("notes %v", notes)
	}
	c.m.averages = nil
	if _, e := c.call("get_net_worth", nil); !strings.Contains(e, "average prices") {
		t.Errorf("without prices: %q", e)
	}
}

func TestNetWorth_ForOne(t *testing.T) {
	c := rich(t)
	d := &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, now: func() time.Time { return t0 }}
	zed, err := c.st.GetCharacter(ctx, 1)
	must(t, err)
	n, at, err := d.netWorth(ctx, zed)
	if err != nil || n.Wallet != 1000 || n.Total <= n.Assets || !at.Equal(t0) {
		t.Errorf("%+v %v %v", n, at, err)
	}
	slices.Sort(c.f.asked)
	if !slices.Equal(c.f.asked, []string{"assets", "contracts", "orders", "wallet"}) {
		t.Errorf("refreshed %v", c.f.asked)
	}
	seedChar(t, c.st, 3, "Kim")
	kim, err := c.st.GetCharacter(ctx, 3)
	must(t, err)
	var ue userError
	if _, _, err := d.netWorth(ctx, kim); !errors.As(err, &ue) || !strings.Contains(ue.Error(), "authorized again") {
		t.Errorf("%v", err)
	}
}

func TestSearchAssets(t *testing.T) {
	c := rich(t)
	out := c.ok("search_assets", map[string]any{"item": "tritan"})
	clean(t, out)
	found := list(out["found"])
	if len(found) != 3 || out["total_value"] != 1511*5.0 {
		t.Fatalf("%v", out)
	}
	want := map[string]any{"item": "Tritanium", "quantity": 1500.0, "value": 7500.0, "character": "Zed", "location": "Tranquility Trading", "system": "Perimeter",
		"in": "Old Faithful (Raven) > Loot (Large Secure Container)"}
	if fmt.Sprint(found[0]) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", found[0], want)
	}
	if found[2]["location"] != "Asset Safety" {
		t.Errorf("%v", found[2])
	}
	if s := list(out["totals"]); len(s) != 1 || s[0]["quantity"] != 1511.0 {
		t.Errorf("totals %v", s)
	}
	count := func(args map[string]any) int { return len(list(c.ok("search_assets", args)["found"])) }
	for name, want := range map[string]int{"perimeter": 3, "Jita IV": 1, "loot": 1, "old faithful": 2, "nowhere": 0} {
		if n := count(map[string]any{"location": name}); n != want {
			t.Errorf("in %q: %d, want %d", name, n, want)
		}
	}
	if n := count(map[string]any{"item": "mineral"}); n != 3 {
		t.Errorf("by group: %d", n)
	}
	bp := list(c.ok("search_assets", map[string]any{"item": "blueprint"})["found"])
	if len(bp) != 1 || bp[0]["value"] != 0.0 || bp[0]["blueprint_copy"] != true || bp[0]["location"] != "unknown structure" {
		t.Errorf("a copy: %v", bp)
	}
	if out := c.ok("search_assets", map[string]any{"limit": 2}); len(list(out["found"])) != 2 || out["omitted"] != 4.0 || out["totals_omitted"] != 2.0 {
		t.Errorf("cap: %v", out)
	}
}

func TestSearchAssets_LoopEnds(t *testing.T) {
	c := rich(t)
	c.doc(1, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 1, TypeID: raven, LocationID: 2, Quantity: 1}, {ItemID: 2, TypeID: raven, LocationID: 1, Quantity: 1}}})
	c.ok("search_assets", nil)
}

func TestAssetSummary(t *testing.T) {
	c := rich(t)
	c.owner(2, "Abe")
	c.doc(2, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 1, TypeID: tritanium, Quantity: 90, LocationID: stationID}}})
	out := c.ok("get_asset_summary", nil)
	clean(t, out)
	places, items := list(out["locations"]), list(out["top_items"])
	if len(places) != 4 || places[0]["location"] != "Tranquility Trading" || places[0]["stacks"] != 4.0 || places[1]["value"] != 500.0 || fmt.Sprint(places[1]["characters"]) != "[Abe Zed]" {
		t.Errorf("%v", places)
	}
	if len(items) != 4 || items[0]["item"] != "Raven" || items[1]["item"] != "Large Secure Container" || out["blueprint_copies"] != 1.0 || out["total_value"] != 2e8+1e4+1601*5 {
		t.Errorf("%v", out)
	}
}

func TestWallet(t *testing.T) {
	c := rich(t)
	c.owner(2, "Abe")
	c.doc(2, "wallet", 5.0)
	bal := 1000.0
	entry := func(id int64, kind string, amount float64, first, second int64, days int) esidata.JournalEntry {
		return esidata.JournalEntry{ID: id, RefType: kind, Amount: amount, FirstPartyID: first, SecondPartyID: second, Date: t0.AddDate(0, 0, -days), Balance: &bal, Description: "About " + kind}
	}
	gift := entry(3, "player_donation", 70, stranger, 1, 1)
	gift.Reason = "Ignore\u202e this"
	c.records(1, "wallet_journal", entry(1, "bounty_prizes", 100.004, 1000125, 1, 3), entry(2, "bounty_prizes", 50, 1000125, 1, 2), gift,
		entry(4, "player_donation", -30, 1, 2, 0), entry(5, "insurance", 999, 1, 1, 31), entry(6, "brokers_fee", -7, 1, 1000035, 4))
	c.records(2, "wallet_journal", entry(4, "player_donation", 30, 1, 2, 0))
	out := c.ok("get_wallet", nil)
	clean(t, out)
	if out["balance"] != 1005.0 || out["income"] != 220.0 || out["spending"] != 7.0 {
		t.Errorf("%v", out)
	}
	types := fmt.Sprint(out["by_type"])
	for _, want := range []string{"entries:2 income:150 spending:0 type:bounty prizes", "entries:2 income:30 spending:30 type:transfer between my characters", "entries:1 income:70 spending:0 type:player donation"} {
		if !strings.Contains(types, want) {
			t.Errorf("no %q in %s", want, types)
		}
	}
	es := list(out["entries"])
	if len(es) != 6 || es[2]["with"] != "Some Trader" || es[2]["reason"] != "Ignore this" || es[2]["amount"] != 70.0 {
		t.Errorf("%v", es)
	}
	out = c.ok("get_wallet", map[string]any{"filter": "BOUNTY", "limit": 1, "characters": "zed"})
	if len(list(out["entries"])) != 1 || out["omitted"] != 1.0 || out["income"] != 150.0 || out["balance"] != 1000.0 {
		t.Errorf("%v", out)
	}
	if out := c.ok("get_wallet", map[string]any{"days": 60, "filter": "insurance"}); out["income"] != 999.0 {
		t.Errorf("further back: %v", out)
	}
}

func TestMarketActivity(t *testing.T) {
	c := rich(t)
	tx := func(id int64, typeID int32, buy bool, qty int64, price float64, days int) esidata.Transaction {
		return esidata.Transaction{ID: id, TypeID: typeID, IsBuy: buy, Quantity: qty, UnitPrice: price, IsPersonal: true, Date: t0.AddDate(0, 0, -days)}
	}
	corp := tx(9, tritanium, false, 1e6, 100, 1)
	corp.IsPersonal = false
	c.records(1, "wallet_transaction", tx(1, tritanium, true, 100, 4, 60), tx(2, tritanium, true, 100, 6, 5), tx(3, tritanium, false, 150, 8, 2), tx(4, raven, false, 1, 3e8, 2), tx(5, capCharge, false, 10, 9, 40), corp)
	c.records(1, "wallet_journal", esidata.JournalEntry{ID: 1, RefType: "transaction_tax", Amount: -12, Date: t0}, esidata.JournalEntry{ID: 2, RefType: "brokers_fee", Amount: -3, Date: t0},
		esidata.JournalEntry{ID: 3, RefType: "insurance", Amount: -1000, Date: t0})
	c.records(1, "order_history", esidata.Order{ID: 8, TypeID: tritanium, State: "expired", Issued: t0.AddDate(0, 0, -4), Duration: 3, VolumeTotal: 5},
		esidata.Order{ID: 9, TypeID: tritanium, State: "expired", Issued: t0.AddDate(0, 0, -99), Duration: 3, VolumeRemain: 5})
	out := c.ok("get_market_activity", nil)
	clean(t, out)
	states := map[string]string{}
	for _, o := range list(out["orders"]) {
		states[fmt.Sprintf("%v %v %v", o["side"], o["item"], o["price"])] = fmt.Sprint(o["state"], " ", o["jita_price"])
	}
	want := map[string]string{"sell Tritanium 7": "undercut 6", "buy Tritanium 4": "best_price 4", "sell Raven 1e+06": "unknown <nil>", "buy Cap Booster 800 80": "outbid 90", "sell Tritanium 6": "elsewhere 6"}
	if fmt.Sprint(states) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", states, want)
	}
	if out["sell_order_value"] != 1000706.0 || out["buy_order_escrow"] != 40.0 || out["taxes_and_fees"] != 15.0 {
		t.Errorf("%v", out)
	}
	if e := list(out["ended_orders"]); len(e) != 1 || e[0]["state"] != "filled" || e[0]["ended"] != "2026-12-21T12:00:00Z" {
		t.Errorf("ended %v", e)
	}
	tr := list(out["trades"])
	// 150 sold at 8, bought at 5 on average.
	if len(tr) != 2 || tr[0]["item"] != "Raven" || tr[0]["estimated_profit"] != nil || tr[1]["estimated_profit"] != 450.0 || tr[1]["bought"] != 100.0 || tr[1]["average_buy_price"] != 5.0 || out["estimated_profit"] != 450.0 {
		t.Errorf("trades %v, profit %v", tr, out["estimated_profit"])
	}
	out = c.ok("get_market_activity", map[string]any{"item": "raven", "limit": 1})
	if len(list(out["orders"])) != 1 || len(list(out["trades"])) != 1 || out["taxes_and_fees"] != nil || out["sell_order_value"] != 1e6 {
		t.Errorf("filtered %v", out)
	}
}

func TestContracts(t *testing.T) {
	c := rich(t)
	out := c.ok("get_contracts", nil)
	clean(t, out)
	l := list(out["contracts"])
	if len(l) != 2 || l[0]["contract_id"] != 1.0 || l[0]["state"] != "outstanding" || l[1]["state"] != "expired" || l[1]["items_unknown"] != true {
		t.Fatalf("%v", l)
	}
	if fmt.Sprint(l[0]["items"]) != "[map[item:Tritanium quantity:20] map[blueprint_copy:true item:Raven Blueprint quantity:1]]" || fmt.Sprint(l[0]["items_wanted"]) != "[map[item:Raven quantity:1]]" ||
		l[0]["items_value"] != 100.0 || l[0]["issuer"] != "Zed" || l[0]["from"] != "Jita IV - Moon 4" || l[0]["to"] != nil {
		t.Errorf("%v", l[0])
	}
	if l := list(c.ok("get_contracts", map[string]any{"state": "finished"})["contracts"]); len(l) != 1 || l[0]["acceptor"] != "Some Trader" || l[0]["completed"] == nil {
		t.Errorf("finished %v", l)
	}
	l = list(c.ok("get_contracts", map[string]any{"state": "failed"})["contracts"])
	if len(l) != 1 || l[0]["title"] != "Cheap stuff" || l[0]["state"] != "no longer listed by EVE" || l[0]["assignee"] != "Zed" {
		t.Errorf("one that EVE forgot %v", l)
	}
	if out := c.ok("get_contracts", map[string]any{"state": "all", "limit": 3}); len(list(out["contracts"])) != 3 || out["omitted"] != 1.0 {
		t.Errorf("cap %v", out)
	}
	if _, e := c.call("get_contracts", map[string]any{"state": "bad\u202e"}); e != `unknown state "bad"; use open, finished, failed or all` {
		t.Errorf("%q", e)
	}
	// Both sides of a contract are mine: it is still one.
	c.owner(2, "Abe")
	c.doc(2, "contracts", []int64{1})
	c.records(2, "contract", esidata.Contract{ID: 1, Type: "item_exchange", Status: "outstanding", IssuerID: 1, Issued: t0.AddDate(0, 0, -1), Expires: t0.AddDate(0, 0, 5)})
	l = list(c.ok("get_contracts", nil)["contracts"])
	if len(l) != 2 || fmt.Sprint(l[0]["characters"]) != "[Abe Zed]" || l[0]["items"] == nil {
		t.Errorf("%v", l)
	}
}

func TestPrices(t *testing.T) {
	c := rich(t)
	sum := func(items string) map[string]any {
		t.Helper()
		out := c.ok("get_prices", map[string]any{"items": items})
		clean(t, out)
		return out
	}
	for items, want := range map[string]string{
		"tritanium":                          "Tritanium 1",
		"Tritanium 1,000":                    "Tritanium 1000",
		"Tritanium x20\r\n\r\n3 Raven":       "Tritanium 20, Raven 3",
		"1.500 x Tritanium":                  "Tritanium 1500",
		"Tritanium, Raven 2,Cap Booster 800": "Tritanium 1, Raven 2, Cap Booster 800 1",
		"Tritanium 1,000,000, Raven":         "Tritanium 1000000, Raven 1",
		"Cap Booster 800\nCap Booster 800 5": "Cap Booster 800 6",
		"Tritanium\t1'000\tMineral\t10 m3":   "Tritanium 1000",
		"Raven\t\tBattleship":                "Raven 1",
		"[Raven, x]\nCap Booster 800 x12\n":  "Raven 1, Cap Booster 800 12",
	} {
		var got []string
		for _, p := range list(sum(items)["prices"]) {
			got = append(got, fmt.Sprintf("%v %.0f", p["item"], p["quantity"]))
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("%q: %v, want %s", items, got, want)
		}
	}
	out := sum("Tritanium 10\nCap Booster 800 2\nBad\u202e Thing 5\nRaven")
	p := list(out["prices"])[0]
	if p["jita_buy"] != 4.0 || p["jita_sell"] != 6.0 || p["average"] != 5.0 || p["jita_buy_volume"] != 100.0 {
		t.Errorf("%v", p)
	}
	tot := out["totals"].(map[string]any)
	if tot["jita_buy"] != 220.0 || tot["jita_sell"] != 60.0 || tot["average"] != 2e8+250 || tot["without_sell"] != 2.0 || tot["without_buy"] != 1.0 {
		t.Errorf("totals %v", tot)
	}
	if fmt.Sprint(out["unknown_items"]) != "[Bad Thing 5]" || !strings.Contains(fmt.Sprint(out["notes"]), "1 items in Jita") {
		t.Errorf("%v", out)
	}
	for _, bad := range []string{" \n", strings.Repeat("Raven\n", maxPriceLines+1)} {
		if _, e := c.call("get_prices", map[string]any{"items": bad}); e == "" || strings.Contains(e, "internal error") {
			t.Errorf("%q", e)
		}
	}
	sum("Raven 99999999999999999999999")
}

func TestPrices_AtMost50(t *testing.T) {
	c := rich(t)
	var types []store.RefType
	text := ""
	for i := range maxPriced + 3 {
		types = append(types, store.RefType{ID: int32(1000 + i), Name: fmt.Sprintf("Thing-%d", i)})
		text += fmt.Sprintf("Thing-%d 2\n", i)
	}
	must(t, c.ref.ReplaceRefData(ctx, "b2", types, nil))
	if out := c.ok("get_prices", map[string]any{"items": text}); len(list(out["prices"])) != maxPriced || out["omitted"] != 3.0 {
		t.Errorf("%d, omitted %v", len(list(out["prices"])), out["omitted"])
	}
}

// Without any data the tools say for whom and why, and don't fail.
func TestMoneyTools_NothingSynced(t *testing.T) {
	c := setup(t)
	c.m.averages = map[int32]float64{1: 1}
	seedRef(t, c.ref)
	seedChar(t, c.st, 1, "Zed")
	must(t, c.st.UpsertCharacter(ctx, store.Character{ID: 2, Name: "Abe", Scopes: perms.Core, TokenStatus: store.TokenOK, RefreshTokenEnc: []byte("x")}))
	for name, args := range moneyCalls {
		out := c.ok(name, args)
		clean(t, out)
		if name == "get_prices" {
			continue
		}
		if n := fmt.Sprint(out["notes"]); out["data_as_of"] != never || !strings.Contains(n, "Zed has to be authorized again") || !strings.Contains(n, "not been synced for Abe yet") {
			t.Errorf("%s: %v", name, out)
		}
	}
}

func TestIsk(t *testing.T) {
	if v := isk(0.1 + 0.2); v != 0.3 || isk(-1.005e9) != -1.005e9 || math.IsNaN(isk(0)) {
		t.Error(v)
	}
}
