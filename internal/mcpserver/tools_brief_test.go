package mcpserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/store"
)

func TestDailyBrief(t *testing.T) {
	c := rich(t)
	c.doc(1, "contracts", []int64{1, 2, 3, 4})
	c.doc(1, "industry_jobs", []esidata.IndustryJob{
		{ID: 1, ActivityID: 1, BlueprintTypeID: ravenBP, ProductTypeID: raven, FacilityID: stationID, Runs: 1, Status: "active", StartDate: t0.Add(-time.Hour), EndDate: t0.Add(5 * time.Hour)},
		{ID: 2, ActivityID: 1, BlueprintTypeID: ravenBP, ProductTypeID: raven, FacilityID: stationID, Runs: 2, Status: "active", StartDate: t0.Add(-time.Hour), EndDate: t0.Add(50 * time.Hour)},
		{ID: 3, ActivityID: 1, BlueprintTypeID: ravenBP, ProductTypeID: raven, FacilityID: stationID, Runs: 3, Status: "active", StartDate: t0.Add(-9 * time.Hour), EndDate: t0.Add(-time.Hour)},
	})
	must(t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: 1, Endpoint: "industry_jobs", LastOK: t0.Add(-3 * time.Hour)}))
	out := c.ok("daily_brief", nil)
	if q := list(out["skill_queues"]); len(q) != 1 || q[0]["state"] != "empty" || q[0]["character"] != "Zed" {
		t.Errorf("queues %v", q)
	}
	if l := list(out["jobs_ending_within_24h"]); len(l) != 1 || l[0]["runs"] != 1.0 {
		t.Errorf("ending %v", l)
	}
	if l := list(out["jobs_ready_to_deliver"]); len(l) != 1 || l[0]["runs"] != 3.0 {
		t.Errorf("ready %v", l)
	}
	// 2 has expired and 4 is offered to Zed; 1 is Zed's own and still open for days.
	var ids []float64
	for _, k := range list(out["contracts_needing_attention"]) {
		ids = append(ids, k["contract_id"].(float64))
	}
	if slices.Sort(ids); !slices.Equal(ids, []float64{2, 4}) {
		t.Errorf("contracts %v", ids)
	}
	if l := list(out["market_orders_beaten"]); len(l) == 0 {
		t.Error("no order was beaten")
	}
	if w, _ := out["wallet"].(map[string]any); w == nil || w["balance"] != 1000.0 {
		t.Errorf("wallet %v", out["wallet"])
	}
	if w, _ := out["net_worth"].(map[string]any); w == nil || w["total"].(float64) <= 1000 || w["change"] != nil {
		t.Errorf("net worth %v", out["net_worth"])
	}
	if out["data_as_of"] != rfc3339(t0.Add(-3*time.Hour)) {
		t.Errorf("data as of %v", out["data_as_of"])
	}
	// What was never fetched is said; mail is off, which is nobody's surprise.
	if n := fmt.Sprint(out["notes"]); !strings.Contains(n, "Zed") || strings.Contains(n, "turned on") {
		t.Errorf("notes %s", n)
	}
	if l := list(out["unread_mail"]); len(l) != 0 {
		t.Errorf("mail %v", l)
	}
	if out["actions_waiting"] != 0.0 {
		t.Errorf("waiting %v", out["actions_waiting"])
	}
}

func TestDailyBrief_SocialOnlyWhereItIsOn(t *testing.T) {
	c, _ := setupSocial(t)
	seedChar(t, c.st, 2, "Abe") // with the option off
	unread := mail(1, alice, "Hello", time.Hour)
	unread.IsRead = false
	seedMail(t, c.st, 1, "text", unread)
	seedNotices(t, c.st, esidata.Notification{Type: "StructureUnderAttack", Text: attackText})
	for i := range 12 {
		seedMail(t, c.st, 1, "text", mail(int64(10+i), alice, "More", 2*time.Hour))
	}
	c.f.asked = nil
	out := c.ok("daily_brief", nil)
	if l := list(out["unread_mail"]); len(l) != briefRows || l[0]["subject"] != "Hello" || out["more"].(map[string]any)["unread_mail"] != 3.0 {
		t.Errorf("mail %v more %v", l, out["more"])
	}
	if l := list(out["notifications"]); len(l) != 1 || l[0]["important"] != true {
		t.Errorf("notifications %v", l)
	}
	n := 0
	for _, ep := range c.f.asked {
		if ep == "mail" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("mail was asked for %d times, for characters with it and without", n)
	}
	must(t, c.st.SetOptions(ctx, 1, nil, store.Synced{}))
	if out := c.ok("daily_brief", nil); len(list(out["unread_mail"])) != 0 || len(list(out["notifications"])) != 0 {
		t.Error("mail is shown with the option off")
	}
}

// Many new contracts that can wait do not push out the old one that cannot.
func TestDailyBrief_FindsTheUrgentContract(t *testing.T) {
	c := rich(t)
	var ids []int64
	var all []any
	for i := range int64(60) {
		ids = append(ids, 100+i)
		all = append(all, esidata.Contract{ID: 100 + i, Type: "item_exchange", Status: "outstanding", IssuerID: 1, Issued: t0.Add(-time.Hour), Expires: t0.AddDate(0, 0, 9)})
	}
	ids = append(ids, 99)
	all = append(all, esidata.Contract{ID: 99, Type: "item_exchange", Status: "outstanding", IssuerID: 1, Issued: t0.AddDate(0, 0, -13), Expires: t0.Add(5 * time.Hour)})
	c.doc(1, "contracts", ids)
	c.records(1, "contract", all...)
	if l := list(c.ok("daily_brief", nil)["contracts_needing_attention"]); len(l) != 1 || l[0]["contract_id"] != 99.0 {
		t.Errorf("%v", l)
	}
}

func TestDailyBrief_Priorities(t *testing.T) {
	c := factory(t)
	c.doc(1, "industry_jobs", []esidata.IndustryJob{{ID: 1, ActivityID: 1, BlueprintTypeID: rifterBP, ProductTypeID: rifter, FacilityID: citadel, Runs: 1, Status: "ready", EndDate: t0.Add(-time.Hour)}})
	c.ok("set_goals", map[string]any{"home_system": "Jita"})
	c.i.threats = map[int64]intel.Threat{jitaID: threat(9, 40, 90)}
	out := c.ok("daily_brief", nil)
	clean(t, out)
	p := fmt.Sprint(out["priorities"])
	for _, want := range []string{"Fill the empty skill queue of Zed.", "It is dangerous in Jita now", "Deliver 1 finished industry jobs.", "Zed has free job slots: 7 of 8 manufacturing"} {
		if !strings.Contains(p, want) {
			t.Errorf("no %q in %s", want, p)
		}
	}
	if dig(out, "home_system", "risk") != "high" || dig(out, "goals", "home_system") != "Jita" {
		t.Errorf("%v", out)
	}
	short := c.ok("daily_brief", map[string]any{"short": true})
	clean(t, short)
	if fmt.Sprint(short["priorities"]) != p || len(list(short["jobs_ready_to_deliver"])) != 0 {
		t.Errorf("%v", short)
	}
}
