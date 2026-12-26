package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

// financeToolNames are the tools of tools_finance.go that TestPublic_ToolSet expects.
var financeToolNames = []string{"get_finances", "plan_finances", "get_goals", "set_goals"}

// financeCalls are calls that work, for TestIsolation_Tools.
var financeCalls = map[string]map[string]any{
	"get_finances": {}, "plan_finances": {"plex_price": 5e6}, "get_goals": {}, "set_goals": {"plex_savings_goal": 500},
}

// earners are Zed, who earns, and Abe, who gets ISK from Zed and buys PLEX.
// It is Tuesday, 22 December, noon.
func earners(t *testing.T) *caller {
	c := rich(t)
	c.owner(2, "Abe")
	must(t, c.st.SetAccountLabel(ctx, 1, "Main"))
	c.doc(1, "wallet", 9e9)
	c.doc(2, "wallet", 1e9)
	c.doc(2, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 1, TypeID: market.PLEX, Quantity: 100, LocationID: stationID, LocationType: "station"}}})
	entry := func(id int64, days int, kind string, amount float64, first, second int64) esidata.JournalEntry {
		return esidata.JournalEntry{ID: id, Date: t0.AddDate(0, 0, -days), RefType: kind, Amount: amount, FirstPartyID: first, SecondPartyID: second}
	}
	c.records(1, "wallet_journal",
		entry(1, 40, "bounty_prizes", 1, 1000125, 1), // before the 30 days
		entry(2, 20, "bounty_prizes", 4e9, 1000125, 1),
		entry(3, 1, "market_transaction", 2e9, stranger, 1),
		entry(4, 1, "transaction_tax", -1e8, 1, 1000035),
		entry(5, 1, "player_donation", -3e9, 1, 2),       // to Abe
		entry(6, 1, "player_donation", 5e8, stranger, 1), // from somebody else
		entry(7, 1, "market_escrow", -7e8, 1, 1),
		entry(8, 1, "market_escrow", 7e8, 1, 1))
	c.records(2, "wallet_journal",
		entry(1, 1, "player_donation", 3e9, 1, 2),
		entry(2, 0, "market_transaction", -2e9, 2, stranger))
	c.records(2, "wallet_transaction", esidata.Transaction{ID: 1, Date: t0, TypeID: market.PLEX, Quantity: 400, UnitPrice: 5e6, IsBuy: true, IsPersonal: true})
	c.m.orders = map[int64]map[int32][]market.Order{jitaHub().region: {market.PLEX: {
		{Price: 5e6, Remain: 500, Min: 1, Location: 60015262}, {Price: 7e6, Remain: 1e6, Min: 1}, {Price: 4e6, Remain: 10, Min: 1, Buy: true}}}}
	return c
}

func TestFinances(t *testing.T) {
	c := earners(t)
	c.kill(1, 77, t0.AddDate(0, 0, -1), 1, raven, "")
	c.worthOn(1, t0, 5e9)
	out := c.ok("get_finances", map[string]any{"period": "week", "periods": 3})
	clean(t, out)
	if out["income"] != 2.5e9 || out["spending"] != 2.1e9 || out["net"] != 4e8 || out["between_my_characters"] != 3e9 {
		t.Errorf("%v", out)
	}
	p := list(out["periods"])
	if len(p) != 3 || p[0]["from"] != "2026-12-21" || p[1]["from"] != "2026-12-14" || p[2]["from"] != "2026-12-07" {
		t.Fatalf("%v", p)
	}
	if p[0]["partial"] != true || p[0]["plex_bought"] != 400.0 || p[0]["plex_cost"] != 2e9 || p[0]["ships_lost"] != 1.0 || p[0]["ship_losses"] != 2e8 || p[0]["net_worth_at_end"] != nil {
		t.Errorf("%v", p[0])
	}
	if k := list(p[0]["by_kind"]); len(k) != 2 || k[0]["kind"] != "market" || k[0]["income"] != 2e9 || k[0]["spending"] != 2.1e9 || k[1]["kind"] != "transfers" || k[1]["net"] != 5e8 {
		t.Errorf("%v", k)
	}
	if w := list(out["by_character"]); w[0]["name"] != "Zed" || w[0]["net"] != 2.4e9 || w[1]["net"] != -2e9 {
		t.Errorf("%v", w)
	}
	if a := list(out["by_account"]); len(a) != 2 || a[0]["name"] != "Main" || a[1]["name"] != "without a label" {
		t.Errorf("%v", a)
	}
	// Alone, Zed's net worth is known, and what went to Abe is still no spending.
	out = c.ok("get_finances", map[string]any{"characters": "Zed", "periods": 1})
	if p := list(out["periods"])[0]; p["net_worth_at_end"] != 5e9 || p["income"] != 6.5e9 || p["spending"] != 1e8 || p["from"] != "2026-12-01" {
		t.Errorf("%v", p)
	}
	if _, e := c.call("get_finances", map[string]any{"period": "year"}); !strings.Contains(e, "month, week or day") {
		t.Error(e)
	}
}

func TestPlanFinances(t *testing.T) {
	c := earners(t)
	out := c.ok("plan_finances", nil)
	clean(t, out)
	if out["omega"] != nil || out["plex_savings"] != nil || !strings.Contains(notes(out), "no goal is stored") {
		t.Errorf("assumed what the user wants: %v", out)
	}
	// 30 days: 6.5 billion in, 0.1 out, PLEX for 2 apart.
	in := out["income"].(map[string]any)
	if in["days_of_history"] != 30.0 || in["net_per_30_days"] != 6.4e9 || in["spent_on_plex_per_30_days"] != 2e9 || out["wallets"] != 1e10 {
		t.Errorf("%v", in)
	}

	c.ok("set_goals", map[string]any{"omega_accounts_paid_with_isk": 2, "plex_savings_goal": 1100, "plex_in_vault": 200, "reserve_isk": 9e9, "hours_per_week": 7})
	out = c.ok("plan_finances", map[string]any{"additional_accounts": 1})
	// 1000 PLEX a month: 500 at 5 million and 500 at 7.
	o := out["omega"].(map[string]any)
	if dig(out, "plex", "isk_per_plex") != 6e6 || o["isk_per_30_days"] != 6e9 || o["status"] != "covered" || o["left_per_30_days"] != 4e8 || o["needed_per_day"] != 2e8 {
		t.Errorf("%v %v", out["plex"], o)
	}
	// 7 hours a week earn 6.4 billion in 30 days; 1.4 billion a week is needed.
	if o["hours_per_week_needed"] != 6.6 {
		t.Errorf("%v", o)
	}
	// 800 PLEX are missing: 500 at 5 million and 300 at 7, 1 billion from the wallets, the rest at 0.4 in 30 days.
	s := out["plex_savings"].(map[string]any)
	if s["plex_owned"] != 300.0 || s["plex_missing"] != 800.0 || s["cost_of_missing"] != 4.6e9 || s["payable_now"] != 1e9 || s["days_to_goal"] != 270.0 || s["date"] != "2027-09-18" {
		t.Errorf("%v", s)
	}
	x := out["expansion"].(map[string]any)
	// Its 500 PLEX come after the others', at 7 million.
	if x["each_must_earn_per_30_days"] != 3.5e9 || x["current_accounts_earn_on_average"] != 3.2e9 || !strings.HasPrefix(x["assessment"].(string), "does not pay for itself") || !strings.Contains(x["assessment"].(string), "does not cover it while") {
		t.Errorf("%v", x)
	}
	if f := list(out["forecast"]); len(f) != 4 || f[0]["wallets"] != 1.04e10 {
		t.Errorf("%v", f)
	}

	// Too little income.
	out = c.ok("plan_finances", map[string]any{"expected_monthly_income_isk": 3e9})
	o = out["omega"].(map[string]any)
	if o["status"] != "short" || o["left_per_30_days"] != -3e9 || o["days_until_wallet_is_at_reserve"] != 10.0 || dig(out, "plex_savings", "days_to_goal") != nil {
		t.Errorf("%v", out)
	}
	if out = c.ok("plan_finances", map[string]any{"omega_accounts": 0}); out["omega"] != nil {
		t.Error("0 does not mean none")
	}
	for args, says := range map[string]string{"omega_days": "give omega_plex", "omega_accounts": "0 to 1000"} {
		if _, e := c.call("plan_finances", map[string]any{args: 1001}); !strings.Contains(e, says) {
			t.Errorf("%s: %s", args, e)
		}
	}
	if _, e := c.call("plan_finances", map[string]any{"plex_savings_goal": 2_000_000}); !strings.Contains(e, "only 1000500 PLEX are on offer") {
		t.Error(e)
	}
	if _, e := c.call("plan_finances", map[string]any{"omega_accounts": 2, "omega_plex": 1 << 62}); !strings.Contains(e, "omega_plex must be at most") {
		t.Error(e)
	}
	c.m.orders[jitaHub().region] = nil
	if _, e := c.call("plan_finances", nil); !strings.Contains(e, "give plex_price") {
		t.Error(e)
	}
}

// What Omega costs is known for one length only.
func TestPlanFinances_OtherOmegaDays(t *testing.T) {
	c := earners(t)
	c.ok("set_goals", map[string]any{"omega_accounts_paid_with_isk": 1, "omega_days": 90, "omega_plex": 1200})
	if o := c.ok("plan_finances", map[string]any{"omega_days": 90})["omega"].(map[string]any); o["plex_for_one_account"] != 1200.0 {
		t.Error(o)
	}
	if _, e := c.call("plan_finances", map[string]any{"omega_days": 365}); !strings.Contains(e, "give omega_plex") {
		t.Errorf("a year at the price of 90 days: %q", e)
	}
	if o := c.ok("plan_finances", map[string]any{"omega_days": 30})["omega"].(map[string]any); o["plex_for_one_account"] != 500.0 {
		t.Error(o)
	}
	if g := c.ok("set_goals", map[string]any{"omega_days": 365})["goals"].(map[string]any); g["omega_plex"] != nil {
		t.Error(g)
	}
}

func TestPlanFinances_LittleHistory(t *testing.T) {
	c := rich(t)
	c.records(1, "wallet_journal", esidata.JournalEntry{ID: 1, Date: t0.AddDate(0, 0, -2), RefType: "bounty_prizes", Amount: 1e9})
	out := c.ok("plan_finances", map[string]any{"omega_accounts": 1, "plex_price": 5e6})
	if out["income"] != nil || dig(out, "omega", "status") != "unknown" || out["forecast"] != nil || !strings.Contains(notes(out), "too few") {
		t.Errorf("%v", out)
	}
}

func TestGoals(t *testing.T) {
	c := rich(t)
	must(t, c.ref.ReplaceRef(ctx, "b2", store.RefData{Systems: []store.RefSystem{{ID: jitaID, Name: "Jita"}}, Regions: []store.RefRegion{{ID: 10000002, Name: "The Forge"}}}))
	c.ok("set_goals", map[string]any{"home_system": "jita", "risk_tolerance": "LOW", "hours_per_week": 5, "activities": "mining\u202e"})
	out := c.ok("set_goals", map[string]any{"hours_per_week": 6})
	clean(t, out)
	if g := out["goals"].(map[string]any); g["home_system"] != "Jita" || g["risk_tolerance"] != "low" || g["hours_per_week"] != 6.0 || len(g) != 4 {
		t.Errorf("%v", g)
	}
	for _, bad := range []map[string]any{{"risk_tolerance": "none"}, {"hours_per_week": 169}, {"reserve_isk": -1}, {"omega_days": -1}, {"home_system": "Nowhere"}} {
		if _, e := c.call("set_goals", bad); e == "" {
			t.Errorf("%v is taken", bad)
		}
	}
	if g := c.ok("get_goals", nil)["goals"].(map[string]any); g["hours_per_week"] != 6.0 {
		t.Errorf("a refused change was stored: %v", g)
	}
	if g := c.ok("set_goals", map[string]any{"forget_all": true})["goals"].(map[string]any); len(g) != 0 {
		t.Errorf("%v", g)
	}
}

func TestPeriodStart(t *testing.T) {
	at := time.Date(2026, 3, 1, 23, 0, 0, 0, time.UTC) // a Sunday
	for period, want := range map[string]string{"day": "2026-03-01", "week": "2026-02-23", "month": "2026-03-01"} {
		if got := periodStart(at, period).Format(time.DateOnly); got != want {
			t.Errorf("%s: %s, want %s", period, got, want)
		}
	}
}
