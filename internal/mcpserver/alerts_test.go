package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/intel"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/store"
)

// alertToolNames are the tools of alerts.go that TestPublic_ToolSet expects.
var alertToolNames = []string{"get_alerts", "set_alerts"}

// alertCalls are calls that work, for TestIsolation_Tools.
var alertCalls = map[string]map[string]any{"get_alerts": {}, "set_alerts": {"every_minutes": 30}}

const hookURL = "https://discord.com/api/webhooks/123/very-secret_1"

func TestAlerts_Settings(t *testing.T) {
	c := characterSetup(t)
	out := c.ok("get_alerts", nil)
	if out["enabled"] != false || out["every_minutes"] != 60.0 || len(out["kinds"].([]any)) != len(alertKinds) {
		t.Errorf("%v", out)
	}
	out = c.ok("set_alerts", map[string]any{"enabled": true, "kinds": "losses, prices", "quiet_hours": "22:00 - 07:00", "discord_webhook": hookURL, "prices": "Rifter < 500,000"})
	if s := fmt.Sprint(out); out["sends_to_discord"] != true || strings.Contains(s, "secret") || out["quiet_hours"] != "22:00-07:00" {
		t.Errorf("%s", s)
	}
	for _, bad := range []map[string]any{{"discord_webhook": "http://discord.com/api/webhooks/1/x"}, {"discord_webhook": "https://discord.com.evil.example/api/webhooks/1/x"}, {"discord_webhook": "https://169.254.169.254/api/webhooks/1/x"},
		{"discord_webhook": "https://discord.com@evil.example/api/webhooks/1/x"}, {"discord_webhook": "https://discord.com/api/webhooks/1/../../users"}, {"discord_webhook": "https://discord.com:8443/api/webhooks/1/x"},
		{"kinds": "gossip"}, {"every_minutes": 5}, {"cooldown_hours": 0}, {"quiet_hours": "late"}, {"wallet_below": -1}, {"prices": "Rifter 5"}, {"prices": "Cheese < 5"}} {
		if _, e := c.call("set_alerts", bad); e == "" {
			t.Errorf("%v is taken", bad)
		}
	}
	if out = c.ok("set_alerts", map[string]any{"discord_webhook": "", "kinds": "all"}); out["sends_to_discord"] != false || out["enabled"] != true || len(out["kinds"].([]any)) != len(alertKinds) {
		t.Errorf("%v", out)
	}
}

func TestAlerts_Check(t *testing.T) {
	c := characterSetup(t)
	now := t0
	c.m.jita = map[int32]market.Quote{rifter: {Buy: 3e5, Sell: 4e5}}
	c.i.threats = map[int64]intel.Threat{jitaID: threat(9, 40, 90)}
	c.ok("set_goals", map[string]any{"home_system": "Jita"})
	d := &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, intel: c.i, now: func() time.Time { return now }}
	var sent []string
	var fails error
	check := func() {
		t.Helper()
		must(t, d.checkAlerts(ctx, func(_ context.Context, to, text string) error {
			if to != hookURL {
				t.Errorf("sent to %s", to)
			}
			if fails == nil {
				sent = append(sent, text)
			}
			return fails
		}))
	}
	if check(); len(sent) != 0 || len(c.f.asked) != 0 {
		t.Fatalf("not turned on, yet %v", sent)
	}
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL, "prices": "Rifter < 500000; Rifter > 400000", "cooldown_hours": 2})
	fails = errors.New("Discord did not answer")
	if check(); !strings.Contains(fmt.Sprint(c.ok("get_alerts", nil)["last_delivery_problem"]), "did not answer") || len(list(c.ok("get_alerts", nil)["recent"])) != 0 {
		t.Error("what was not delivered counts as told")
	}
	fails = nil
	if check(); len(sent) != 0 {
		t.Error("checked again before its time")
	}
	now = now.Add(time.Hour)
	check()
	if len(sent) != 1 || !strings.Contains(sent[0], "Rifter sells for 400000") || strings.Contains(sent[0], "is bought for") || !strings.Contains(sent[0], "high danger in Jita") || !strings.Contains(sent[0], "Zed: the skill queue is") {
		t.Fatalf("%q", sent)
	}
	if len(c.f.asked) != 0 {
		t.Errorf("EVE was asked for %v", c.f.asked)
	}
	now = now.Add(time.Hour)
	if check(); len(sent) != 1 {
		t.Errorf("told twice: %q", sent)
	}
	// New things are told at once, old ones after the cooldown.
	c.m.jita[rifter] = market.Quote{Buy: 4.5e5, Sell: 4.6e5}
	if check(); len(sent) != 1 {
		t.Error("too early")
	}
	now = now.Add(time.Hour)
	if check(); len(sent) != 2 || !strings.Contains(sent[1], "is bought for 450000") || !strings.Contains(sent[1], "sells for") {
		t.Errorf("%q", sent)
	}
	// Nothing in the quiet hours; it is 15:00.
	c.ok("set_alerts", map[string]any{"quiet_hours": "14:00-20:00"})
	now = now.Add(4 * time.Hour)
	if check(); len(sent) != 2 {
		t.Error("sent in the quiet hours")
	}
	now = now.Add(2 * time.Hour)
	if check(); len(sent) != 3 {
		t.Error("nothing after the quiet hours")
	}
	if l := list(c.ok("get_alerts", nil)["recent"]); len(l) < 3 || l[0]["sent_to_discord"] != true || l[0]["at"] != "2026-12-22T21:00:00Z" {
		t.Errorf("%v", l)
	}
}

// Two changes at once both count: none brings back what the other removed.
func TestSettings_AtTheSameTime(t *testing.T) {
	c := characterSetup(t)
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL})
	var all sync.WaitGroup
	for _, in := range []setAlertsIn{{Webhook: new("")}, {Cooldown: new(5)}, {Every: new(20)}, {WalletMin: new(1e6)}} {
		all.Go(func() {
			if _, err := (&deps{st: c.st, ref: c.ref, now: func() time.Time { return t0 }}).setAlerts(ctx, in); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	p, err := setting[alertPrefs](ctx, c.st, alertsSetting)
	if must(t, err); p.Webhook != "" || p.Cooldown != 5 || p.Every != 20 || p.WalletMin != 1e6 || !p.Enabled {
		t.Errorf("%+v", p)
	}
	// What was read before another change is not written.
	if ok, err := c.st.SwapSetting(ctx, alertsSetting, "old", "new"); ok || err != nil {
		t.Error(ok, err)
	}
}

func TestAlerts_ManyPrices(t *testing.T) {
	c := characterSetup(t)
	c.ok("set_alerts", map[string]any{"prices": strings.Repeat("rifter < 500,000\n", mostWatches)})
	p, err := setting[alertPrefs](ctx, c.st, alertsSetting)
	must(t, err)
	list, err := (&deps{ref: c.ref}).watches(ctx, p.Prices)
	if err != nil || len(list) != mostWatches || !strings.HasPrefix(p.Prices, "Rifter < 500000; ") {
		t.Errorf("%d %v %q", len(list), err, p.Prices)
	}
}

// slowMarket is a market during whose answer something else happens.
type slowMarket struct {
	*fakeMarket
	meanwhile func()
}

func (m slowMarket) Orders(ctx context.Context, region int64, ids []int32) (map[int32]market.Book, error) {
	m.meanwhile()
	return m.fakeMarket.Orders(ctx, region, ids)
}

func TestAlerts_RemovedMeanwhile(t *testing.T) {
	c := characterSetup(t)
	c.m.jita = map[int32]market.Quote{rifter: {Buy: 3e5, Sell: 4e5}}
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL, "prices": "Rifter < 500000"})
	asked := false
	d := &deps{st: c.st, ref: c.ref, esi: c.f, intel: c.i, now: func() time.Time { return t0 }, market: slowMarket{c.m, func() {
		asked = true
		c.ok("set_alerts", map[string]any{"discord_webhook": ""})
	}}}
	must(t, d.checkAlerts(ctx, func(context.Context, string, string) error { t.Error("sent to a webhook that was removed"); return nil }))
	if !asked {
		t.Error("nothing happened meanwhile")
	}
}

// A loss is told however many kills came after it.
func TestAlerts_LossAmongKills(t *testing.T) {
	c := characterSetup(t)
	c.kill(1, 1, t0.Add(-2*time.Hour), 1, rifter, "")
	for i := range 2 * briefRows {
		c.kill(1, int64(100+i), t0.Add(-time.Duration(i+1)*time.Minute), 99, rifter, "")
	}
	got, err := (&deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, intel: c.i, now: func() time.Time { return t0 }}).findAlerts(ctx, alertPrefs{Kinds: []string{"losses"}})
	if must(t, err); len(got) != 1 || got[0].key != "losses 1" {
		t.Errorf("%+v", got)
	}
}

// None counts as told that was not in a message.
func TestAlerts_ManyMessages(t *testing.T) {
	c := characterSetup(t)
	const losses = 100
	for i := range losses {
		c.kill(1, int64(1000+i), t0.Add(-time.Duration(i+1)*time.Minute), 1, rifter, "")
	}
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL, "kinds": "losses"})
	d := &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, intel: c.i, now: func() time.Time { return t0 }}
	lines, n := 0, 0
	must(t, d.checkAlerts(ctx, func(_ context.Context, _, text string) error {
		if n++; n > 1 {
			return errors.New("down")
		}
		lines = strings.Count(text, "\n- ")
		return nil
	}))
	s, err := setting[alertState](ctx, c.st, alertedSetting)
	if must(t, err); lines < 12 || lines >= losses || len(s.Told) != lines || s.Failed == "" {
		t.Errorf("%d of %d lines, told %d, %q", lines, losses, len(s.Told), s.Failed)
	}
}

// manyLosses are more alerts than fit into one message.
func manyLosses(t *testing.T) (*caller, *deps, *time.Time) {
	c, now := characterSetup(t), t0
	for i := range 100 {
		c.kill(1, int64(1000+i), t0.Add(-time.Duration(i+1)*time.Minute), 1, rifter, "")
	}
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL, "kinds": "losses", "cooldown_hours": 1})
	return c, &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, intel: c.i, now: func() time.Time { return now }}, &now
}

// A change counts before each message, not only before the first.
func TestAlerts_ChangedBetweenMessages(t *testing.T) {
	for name, change := range map[string]map[string]any{"webhook removed": {"discord_webhook": ""}, "other kinds": {"kinds": "prices"}, "quiet now": {"quiet_hours": "00:00-23:59"}, "off": {"enabled": false}} {
		c, d, _ := manyLosses(t)
		n := 0
		must(t, d.checkAlerts(ctx, func(context.Context, string, string) error { n++; c.ok("set_alerts", change); return nil }))
		s, err := setting[alertState](ctx, c.st, alertedSetting)
		if must(t, err); n != 1 || len(s.Told) == 0 || len(s.Told) == 100 || !s.Checked.IsZero() {
			t.Errorf("%s: %d messages, told %d, checked %v", name, n, len(s.Told), s.Checked)
		}
	}
	// Nor is anything sent that was looked for before the quiet hours.
	c, d, now := manyLosses(t)
	c.ok("set_alerts", map[string]any{"quiet_hours": t0.Add(time.Hour).Format("15:04") + "-" + t0.Add(2*time.Hour).Format("15:04"), "kinds": "losses, prices", "prices": "Rifter < 500000"})
	d.market = slowMarket{c.m, func() { *now = t0.Add(time.Hour) }}
	must(t, d.checkAlerts(ctx, func(context.Context, string, string) error { t.Error("sent in the quiet hours"); return nil }))
}

// What was delivered stays told when the time runs out during the next message,
// and what was not comes first at the next check.
func TestAlerts_TimeRunsOut(t *testing.T) {
	c, d, now := manyLosses(t)
	short, cancel := context.WithCancel(ctx)
	defer cancel()
	var texts []string
	must(t, d.checkAlerts(short, func(_ context.Context, _, text string) error {
		if len(texts) == 1 {
			cancel()
			return errors.New("no answer from Discord")
		}
		texts = append(texts, text)
		return nil
	}))
	s, err := setting[alertState](ctx, c.st, alertedSetting)
	first := maps.Clone(s.Told)
	if must(t, err); len(first) != strings.Count(texts[0], "\n- ") || len(s.Recent) != alertsKept {
		t.Fatalf("told %d of %q", len(first), texts)
	}
	// An hour later all may be told again, but one message only gets through.
	*now, texts = t0.Add(time.Hour), nil
	must(t, d.checkAlerts(ctx, func(_ context.Context, _, text string) error {
		if len(texts) == 1 {
			return errors.New("down")
		}
		texts = append(texts, text)
		return nil
	}))
	s, err = setting[alertState](ctx, c.st, alertedSetting)
	if must(t, err); len(s.Told) != 100 {
		t.Errorf("%d of 100 were ever told", len(s.Told))
	}
}

// Without a webhook an alert is told only when get_alerts has it.
func TestAlerts_ManyWithoutWebhook(t *testing.T) {
	c, d, now := manyLosses(t)
	c.ok("set_alerts", map[string]any{"discord_webhook": ""})
	seen := map[string]bool{}
	for i := range 2 {
		*now = t0.Add(time.Duration(i) * time.Hour)
		must(t, d.checkAlerts(ctx, func(context.Context, string, string) error { t.Error("sent"); return nil }))
		s, err := setting[alertState](ctx, c.st, alertedSetting)
		if must(t, err); len(s.Recent) != alertsKept || len(s.Told) != (i+1)*alertsKept {
			t.Errorf("check %d: %d kept, %d told", i, len(s.Recent), len(s.Told))
		}
		for k := range s.Told {
			seen[k] = true
		}
	}
	if len(seen) != 100 {
		t.Errorf("%d of 100 were ever told", len(seen))
	}
}

// A check that found nothing doesn't put off what the user asked for meanwhile.
func TestAlerts_ChangedWhileNothingFound(t *testing.T) {
	c := characterSetup(t)
	c.kill(1, 1, t0.Add(-time.Hour), 1, rifter, "")
	c.m.jita = map[int32]market.Quote{rifter: {Buy: 3e5, Sell: 4e5}}
	c.ok("set_alerts", map[string]any{"enabled": true, "discord_webhook": hookURL, "kinds": "prices", "prices": "Rifter < 5", "every_minutes": 1440})
	d := &deps{st: c.st, ref: c.ref, esi: c.f, intel: c.i, now: func() time.Time { return t0 }, market: slowMarket{c.m, func() { c.ok("set_alerts", map[string]any{"kinds": "losses"}) }}}
	n := 0
	for range 2 {
		must(t, d.checkAlerts(ctx, func(context.Context, string, string) error { n++; return nil }))
	}
	if n != 1 {
		t.Errorf("%d messages about the loss", n)
	}
}

func TestAlerts_QuietPastMidnight(t *testing.T) {
	p := alertPrefs{QuietFrom: "22:00", QuietTo: "07:00"}
	for at, want := range map[string]bool{"21:59": false, "22:00": true, "00:30": true, "06:59": true, "07:00": false} {
		h, _ := time.Parse("15:04", at)
		if p.quiet(h) != want {
			t.Errorf("%s: %v", at, !want)
		}
	}
}

// Each user is told of their own characters only, at their own address, and
// one who is suspended of nothing. No log line has the address.
func TestAlerts_IsolationOfUsers(t *testing.T) {
	e := newEndpoint(t)
	b := e.users.Of(e.users.B).Store
	seedChar(t, b, 900000001, "Quorra")
	hookB := "https://discord.com/api/webhooks/456/bert-secret"
	for st, hook := range map[*store.User]string{e.st: hookURL, b: hookB} {
		must(t, putSetting(ctx, st, alertsSetting, alertPrefs{Enabled: true, Webhook: hook, Kinds: []string{"skill_queue"}}))
	}
	got := map[string]string{}
	status := 204
	w := &Watcher{users: e.users.Registry, log: e.sec.Log, deps: func(sp *accounts.Space) *deps {
		return &deps{st: sp.Store, ref: e.ref, esi: &fakeESI{}, market: &fakeMarket{}, intel: &fakeIntel{}, now: e.sec.Now, log: e.sec.Log}
	}, http: &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		var m struct{ Content string }
		must(t, json.NewDecoder(r.Body).Decode(&m))
		got[r.URL.String()] += m.Content
		if r.Header.Get("Authorization") != "" {
			t.Error("a token was sent")
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	})}}
	w.check(ctx)
	if len(got) != 2 || !strings.Contains(got[hookURL], "Zed") || strings.Contains(got[hookURL], "Quorra") || !strings.Contains(got[hookB], "Quorra") || strings.Contains(got[hookB], "Zed") {
		t.Errorf("%v", got)
	}
	clear(got)
	must(t, e.users.Suspend(ctx, e.users.B.ID))
	e.now, status = e.now.Add(24*time.Hour), 500
	w.check(ctx)
	if _, ok := got[hookB]; ok || len(got) != 1 {
		t.Errorf("after suspending: %v", got)
	}
	s, err := setting[alertState](ctx, e.st, alertedSetting)
	must(t, err)
	if !strings.Contains(s.Failed, "HTTP 500") || strings.Contains(s.Failed+e.logs.String(), "secret") {
		t.Errorf("%q %s", s.Failed, e.logs)
	}
}

// A webhook is a credential, and goals are nobody else's business.
func TestSettings_NotAudited(t *testing.T) {
	e := newEndpoint(t)
	e.serve(&fakeESI{answer: staticAnswers}, func(*accounts.Space) []tool { return nil })
	for tool, args := range map[string]map[string]any{"set_alerts": {"discord_webhook": hookURL}, "set_goals": {"activities": "secret plans"}} {
		if w := e.request(call(tool, args)); w.Code != 200 || strings.Contains(w.Body.String(), `"isError":true`) {
			t.Fatalf("%s: %s", tool, w.Body)
		}
		if r := e.auditRows()[0]; r.Tool != tool || r.Outcome != "ok" || !strings.HasPrefix(r.Args, `{"bytes":`) || strings.Contains(r.Args, "secret") {
			t.Errorf("%+v", r)
		}
	}
	if strings.Contains(e.logs.String(), "secret") {
		t.Error(e.logs)
	}
}
