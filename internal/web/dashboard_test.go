package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/market"
	"github.com/Coop25/eve-mcp/internal/mcpserver"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

// boardESI is EVE for the dashboard: it knows Jita, its station and one item.
type boardESI struct{ *fakeEVE }

func (boardESI) EnsureFresh(context.Context, *accounts.Space, int64, string) error { return nil }

func (boardESI) Names(ctx context.Context, sp *accounts.Space, _ int64, _ []int64) (map[int64]store.Name, error) {
	n := store.Name{ID: 60003760, Name: "Jita IV - Moon 4 <b>", Category: "station", UpdatedAt: time.Now()}
	return map[int64]store.Name{n.ID: n}, sp.Store.PutNames(ctx, []store.Name{n})
}

// Call answers a search for places; the rest is noted.
func (e boardESI) Call(ctx context.Context, sp *accounts.Space, id int64, r syncer.Call) (esi.Meta, error) {
	if strings.Contains(r.Path, "strict=false") {
		answer := `{}`
		if strings.Contains(r.Path, "categories=station&") && strings.Contains(strings.ToLower(r.Path), "search=jita") {
			answer = `{"station":[60003760]}`
		}
		return esi.Meta{}, json.Unmarshal([]byte(answer), r.Out)
	}
	return e.call(ctx, sp, id, r)
}

func (boardESI) Public(_ context.Context, _, _ string, body, out any) (esi.Meta, error) {
	answer := `{}`
	if l := body.([]string); strings.EqualFold(l[0], "Jita") {
		answer = `{"systems":[{"id":30000142,"name":"Jita"}]}`
	}
	return esi.Meta{}, json.Unmarshal([]byte(answer), out)
}

type boardMarket struct{ mcpserver.Market } // nil: the dashboard uses nothing else

func (boardMarket) Averages(context.Context) (map[int32]float64, error) {
	return map[int32]float64{638: 7.559e9}, nil
}
func (boardMarket) Jita(context.Context, []int32) (map[int32]market.Quote, error) { return nil, nil }
func (boardMarket) Adjusted(context.Context) (map[int32]float64, error)           { return nil, nil }
func (boardMarket) CostIndices(context.Context) (map[int64]market.CostIndex, error) {
	return nil, nil
}

// wealthy gives u a character with a ship in Jita that earned something.
func (f *fixture) wealthy(u accounts.User, id int64, name string) {
	f.t.Helper()
	f.actor(u, id, name)
	st, now := f.Of(u).Store, time.Now()
	j, _ := json.Marshal(esidata.JournalEntry{ID: 1, Date: now, RefType: "bounty_prizes", Amount: 2.69e8})
	_, err := st.PutRecords(ctx, id, "", "wallet_journal", []store.Record{{ID: 1, At: now, Body: j}})
	errs := []error{err, f.ref.ReplaceRef(ctx, "b", store.RefData{Types: []store.RefType{{ID: 638, Name: "Raven", GroupName: "Battleship"}}}),
		st.PutDocument(ctx, id, "", "wallet", 1.5e6, now), st.PutDocument(ctx, id, "", "orders", []esidata.Order{}, now), st.PutDocument(ctx, id, "", "contracts", []int64{}, now),
		st.PutDocument(ctx, id, "", "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 1, TypeID: 638, Quantity: 1, LocationID: 60003760, LocationFlag: "Hangar"}}}, now)}
	for _, ep := range []string{"wallet", "wallet_journal", "orders", "contracts", "assets"} {
		errs = append(errs, st.PutSyncState(ctx, store.SyncState{CharacterID: id, Endpoint: ep, LastOK: now}))
	}
	for _, err := range errs {
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

func TestISK(t *testing.T) {
	for v, want := range map[float64]string{0: "0", 0.001: "0", -0.001: "0", 12.5: "12.5", 950: "950", 999.4: "999", 999.6: "1 thousand", 2.69e8: "269 million", 7.559e9: "7.56 billion",
		999_999_999: "1 billion", 4e9: "4 billion", 1e10: "10 billion", 12.34e9: "12.3 billion", -2.54e9: "−2.54 billion", 1.2e12: "1.2 trillion", 5e15: "5000 trillion"} {
		if got := isk(v); got != want {
			t.Errorf("%v: %q, want %q", v, got, want)
		}
	}
}

func TestDashboard_Page(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	has(t, "nobody", f.get("/dashboard").Body.String(), "No characters yet", "!Send characters")
	f.actor(f.A, 6, "New")
	has(t, "not synced", f.get("/dashboard").Body.String(), `<dt>Wallet</dt><dd><span class="dim">Not known</span>`)
	if err := f.Of(f.A).Store.DeleteCharacter(ctx, 6); err != nil {
		t.Fatal(err)
	}
	f.wealthy(f.A, 7, "Zed")
	f.wealthy(f.A, 8, "Abe")
	has(t, "all", f.get("/dashboard").Body.String(), "15.1 billion", "3 million", "538 million", "Raven", "Jita IV - Moon 4 &lt;b&gt;", "Bounty"[1:], `href="/dashboard?character=7"`,
		`name="place" value="60003760"`, `value="7" checked`, `value="8" checked`, "By character", time.Now().UTC().Format("January 2006"), `d="M1 120V`, "!ZgotmplZ", "!7,559 M")
	has(t, "one", f.get("/dashboard?character=7&q=raven").Body.String(), "7.56 billion", "269 million", `value="7" checked`, `value="8">`, "!By character", `value="raven"`, `href="/dashboard?character=8&amp;q=raven"`)
	has(t, "search", f.get("/dashboard?q=%3Cscript%3E").Body.String(), "Nothing fits this search", "!<script>")
	for _, q := range []string{"x", "-1", "99"} {
		if w := f.get("/dashboard?character=" + q); w.Code != 404 {
			t.Errorf("%s: %d", q, w.Code)
		}
	}
	if err := f.Of(f.A).Store.SetOptions(ctx, 7, nil, store.Synced{}); err != nil {
		t.Fatal(err)
	}
	has(t, "off", f.get("/dashboard").Body.String(), `value="7" disabled`, `href="/characters/7/options"`)
}

func (f *fixture) send(kv url.Values) (code int, to string) {
	f.t.Helper()
	w := f.do(newRequest("POST", "/dashboard/route", kv))
	return w.Code, w.Header().Get("Location")
}

func TestDashboard_Route(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	f.wealthy(f.A, 7, "Zed")
	f.wealthy(f.A, 8, "Abe")
	code, to := f.send(url.Values{"character": {"7", "8"}, "destination": {"jita"}, "do": {"add"}, "view": {"7"}, "q": {"raven"}})
	if code != http.StatusSeeOther || to != "/dashboard?character=7&q=raven" {
		t.Fatal(code, to)
	}
	sent := strings.Join(f.eve.all(), "\n")
	if len(f.eve.all()) != 2 || strings.Count(sent, "clear_other_waypoints=false&destination_id=30000142") != 2 || !strings.Contains(sent, f.A.ID+"/7 POST") || !strings.Contains(sent, f.A.ID+"/8 POST") {
		t.Errorf("sent %s", sent)
	}
	has(t, "told", f.get(to).Body.String(), "<strong>Zed</strong> Sent: Jita", "<strong>Abe</strong> Sent: Jita")
	has(t, "told once", f.get(to).Body.String(), "!Sent: Jita")

	f.eve.sent = nil
	f.get("/dashboard") // which learns the name
	f.send(url.Values{"character": {"7"}, "place": {"60003760"}, "do": {"add"}})
	if s := strings.Join(f.eve.all(), ""); !strings.Contains(s, "clear_other_waypoints=true&destination_id=60003760") {
		t.Errorf("sent %s", s)
	}

	f.eve.sent = nil
	for note, form := range map[string]url.Values{"route_nobody": {"destination": {"Jita"}}, "route_nowhere": {"character": {"7"}, "destination": {" "}}} {
		if w := f.do(newRequest("POST", "/dashboard/route", form)); noteOf(w) != note {
			t.Errorf("%s: %d %s", note, w.Code, noteOf(w))
		}
	}
	f.send(url.Values{"character": {"7"}, "destination": {"Nowhere <i>"}})
	has(t, "unknown place", f.get("/dashboard").Body.String(), "Nowhere &lt;i&gt;")
	if l := f.eve.all(); len(l) != 1 || strings.Contains(l[0], "/ui/") { // the search for a structure
		t.Errorf("sent %v", l)
	}
	f.as(f.Admin)
	has(t, "on record", f.get("/admin/security").Body.String(), "Set a route on the dashboard")
	f.as(f.A)
	r := newRequest("POST", "/dashboard/route", url.Values{"character": {"7"}, "destination": {"Jita"}})
	r.Header.Set("Origin", "https://evil.example")
	if w := f.do(r); w.Code != 403 {
		t.Errorf("from another site: %d", w.Code)
	}
}

func TestDashboard_ChooseAPlace(t *testing.T) {
	f := setup(t)
	f.as(f.A)
	f.wealthy(f.A, 7, "Zed")
	f.wealthy(f.A, 8, "Abe")
	stored, found := `<select name="stored"><option value="">None chosen</option><option value="60003760">Jita IV - Moon 4 &lt;b&gt; · 15.1 billion</option>`, `<select name="found"><option value="">Choose one</option><option value="60003760">Jita IV - Moon 4 &lt;b&gt; · station</option>`
	has(t, "at first", f.get("/dashboard").Body.String(), stored, `!name="found"`)

	// Looking sends nobody, and keeps who was ticked.
	code, to := f.send(url.Values{"character": {"8"}, "destination": {"Jita"}, "do": {"find"}, "stored": {""}})
	if code != 303 || to != "/dashboard#send" || len(f.eve.all()) != 0 {
		t.Errorf("%d %s %v", code, to, f.eve.all())
	}
	has(t, "found", f.get("/dashboard").Body.String(), found, `value="8" checked`, `!value="7" checked`)
	// So does a name that is not exact.
	if w := f.do(newRequest("POST", "/dashboard/route", url.Values{"character": {"7"}, "destination": {"jita iv - m"}, "do": {"set"}})); noteOf(w) != "route_choose" {
		t.Errorf("not exact: %q", noteOf(w))
	}
	has(t, "not exact", f.get("/dashboard").Body.String(), found, "!Sent:")
	f.send(url.Values{"character": {"7"}, "destination": {"Zzz"}, "do": {"find"}})
	has(t, "nothing", f.get("/dashboard").Body.String(), "No place with “Zzz”", `name="destination" value="Zzz"`)
	if strings.Contains(strings.Join(f.eve.all(), ""), "/ui/") {
		t.Errorf("sent %v", f.eve.all())
	}

	for _, list := range []string{"found", "stored"} {
		f.eve.sent = nil
		f.send(url.Values{"character": {"7"}, list: {"60003760"}, "do": {"add"}})
		if s := strings.Join(f.eve.all(), ""); !strings.Contains(s, "clear_other_waypoints=false&destination_id=60003760") {
			t.Errorf("%s: %s", list, s)
		}
	}
	f.eve.sent = nil
	for note, form := range map[string]url.Values{"route_which": {"character": {"7"}, "destination": {"Jita"}, "stored": {"60003760"}, "do": {"set"}}, "find_short": {"destination": {"Ji"}, "do": {"find"}}} {
		if w := f.do(newRequest("POST", "/dashboard/route", form)); noteOf(w) != note || len(f.eve.all()) != 0 {
			t.Errorf("%s: %s %v", note, noteOf(w), f.eve.all())
		}
	}
}

func TestDashboard_NotTheirs(t *testing.T) {
	f := setup(t)
	f.wealthy(f.A, 7, "Zed")
	f.wealthy(f.B, 9, "Bravo")
	f.as(f.A)
	a, b := f.get("/dashboard?character=9"), f.get("/dashboard?character=99")
	if a.Code != 404 || a.Body.String() != b.Body.String() {
		t.Errorf("%d %q %q", a.Code, a.Body, b.Body)
	}
	has(t, "page", f.get("/dashboard").Body.String(), "Zed", "!Bravo")
	for _, id := range []string{"9", "99", "x"} {
		if code, _ := f.send(url.Values{"character": {"7", id}, "destination": {"Jita"}}); code != 404 || len(f.eve.all()) != 0 {
			t.Errorf("%s: %d %v", id, code, f.eve.all())
		}
	}
}

func TestDashboard_LocalDoor(t *testing.T) {
	f := setupPanel(t, true)
	f.wealthy(f.Admin, 7, "Zed")
	has(t, "page", f.get("/dashboard").Body.String(), "7.56 billion", "!Send characters", "!Set destination", "!/dashboard/route")
	if code, _ := f.send(url.Values{"character": {"7"}, "destination": {"Jita"}}); code != 404 && code != 405 || len(f.eve.all()) != 0 {
		t.Errorf("%d", code)
	}
}

// A browser presses a form's first button when somebody hits Enter.
func TestDashboard_EnterSetsWhatIsTyped(t *testing.T) {
	f := setup(t)
	f.wealthy(f.Admin, 7, "Zed")
	b := f.get("/dashboard").Body.String()
	if set, item := strings.Index(b, `name="do" value="set"`), strings.Index(b, `form="send"`); set < 0 || item < set {
		t.Errorf("set %d, item %d", set, item)
	}
}

func TestDashboard_NoRecordNoRoute(t *testing.T) {
	f := setup(t)
	f.wealthy(f.Admin, 7, "Zed")
	f.srv.user.record = brokenRecord{}
	if code, _ := f.send(url.Values{"character": {"7"}, "destination": {"Jita"}}); code != 500 || len(f.eve.all()) != 0 {
		t.Errorf("%d %v", code, f.eve.all())
	}
}

type brokenRecord struct{}

func (brokenRecord) Record(context.Context, security.AuditEntry) error { return http.ErrAbortHandler }
