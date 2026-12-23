package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/perms"
	"github.com/Coop25/eve-mcp/internal/store"
)

func (c *caller) deps() *deps {
	return &deps{st: c.st, ref: c.ref, esi: c.f, market: c.m, now: func() time.Time { return t0 }}
}

func (c *caller) board(q DashboardQuery) Dashboard {
	c.t.Helper()
	b, err := c.deps().dashboard(ctx, q)
	must(c.t, err)
	return b
}

func entryAt(id int64, kind string, amount float64, first, second int64, at time.Time) esidata.JournalEntry {
	return esidata.JournalEntry{ID: id, RefType: kind, Amount: amount, FirstPartyID: first, SecondPartyID: second, Date: at}
}

// two is rich with a second character. Zed sent Abe 500, and has a month before.
func two(t *testing.T) *caller {
	c := rich(t)
	c.owner(2, "Abe")
	c.doc(2, "wallet", 50.0)
	c.doc(2, "assets", esidata.Assets{Items: []esidata.Asset{{ItemID: 200, TypeID: capCharge, Quantity: 3, LocationID: jitaID, LocationFlag: "Hangar"}}})
	c.doc(2, "orders", []esidata.Order{})
	c.doc(2, "contracts", []int64{})
	nov := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	c.records(1, "wallet_journal", entryAt(1, "bounty_prizes", 300, 0, 1, nov), entryAt(2, "bounty_prizes", 900, 0, 1, nov.Add(time.Second)),
		entryAt(3, "player_donation", -500, 1, 2, t0), entryAt(4, "brokers\u202e_fee", -25, 1, 0, t0))
	c.records(2, "wallet_journal", entryAt(3, "player_donation", 500, 1, 2, t0))
	return c
}

func TestDashboard_All(t *testing.T) {
	c := two(t)
	c.worthOn(1, t0.AddDate(0, 0, -30), 1e8)
	b := c.board(DashboardQuery{})
	if b.Wallet != 1050 || !b.HasWorth || b.Worth < 2e8 || b.HasChange || len(b.Characters) != 2 || len(b.Notes) != 0 || !b.AsOf.Equal(t0) {
		t.Errorf("%+v", b)
	}
	if b.Income != 900 || b.Spending != 25 {
		t.Errorf("what they sent each other counts: in %v, out %v", b.Income, b.Spending)
	}
	if len(b.Sources) != 1 || b.Sources[0] != (DashboardFlow{"bounty prizes", 900}) || len(b.Costs) != 1 || b.Costs[0] != (DashboardFlow{"brokers fee", 25}) {
		t.Errorf("%+v %+v", b.Sources, b.Costs)
	}
	i := b.Items[0]
	if i.Item != "Raven" || i.Value != 2e8 || i.Character != "Zed" || i.System != "Perimeter" || i.Place != citadel || !strings.HasPrefix(i.Location, "Tranquility") || strings.Contains(i.Location, "\u202e") {
		t.Errorf("%+v", i)
	}
	if j := slices.IndexFunc(b.Items, func(i DashboardItem) bool { return i.Quantity == 1500 }); j < 0 || !strings.Contains(b.Items[j].In, "Loot") {
		t.Errorf("not inside the ship: %+v", b.Items)
	}
	for _, i := range b.Items {
		if known := i.Location != "Asset Safety" && i.Location != "unknown structure"; (i.Place != 0) != known {
			t.Errorf("%q leads to %d", i.Location, i.Place)
		}
		if i.Copy && i.Value != 0 {
			t.Errorf("a copy has a price: %+v", i)
		}
	}
}

func TestDashboard_OldestData(t *testing.T) {
	c := two(t)
	old := t0.Add(-24 * time.Hour)
	must(t, c.st.PutSyncState(ctx, store.SyncState{CharacterID: 2, Endpoint: "orders", LastOK: old}))
	if b := c.board(DashboardQuery{}); !b.AsOf.Equal(old) {
		t.Errorf("as of %v", b.AsOf)
	}
}

func TestDashboard_OneCharacter(t *testing.T) {
	c := two(t)
	c.worthOn(1, t0.AddDate(0, 0, -30), 1e8)
	b := c.board(DashboardQuery{Character: 1})
	if b.Wallet != 1000 || b.Income != 900 || b.Spending != 525 || !b.HasChange || b.Change != b.Worth-1e8 {
		t.Errorf("%+v", b)
	}
	if b.Costs[0] != (DashboardFlow{ownTransfer, 500}) {
		t.Errorf("%+v", b.Costs)
	}
	if len(b.Characters) != 2 || len(b.Rows) != 1 { // to pick from; shown
		t.Errorf("%+v", b)
	}
	for _, i := range b.Items {
		if i.Character != "Zed" {
			t.Errorf("%+v", i)
		}
	}
}

func TestDashboard_Months(t *testing.T) {
	c := two(t)
	b := c.board(DashboardQuery{})
	if len(b.Months) != 2 || b.Months[0] != (DashboardMonth{Key: "2026-11", Income: 300, Partial: true}) || b.Months[1].Income != 900 || !b.Months[1].Partial || b.Month != "2026-12" {
		t.Errorf("%+v", b.Months)
	}
	if b = c.board(DashboardQuery{Month: "2026-11"}); b.Month != "2026-11" || b.Income != 300 || b.Spending != 0 || len(b.Costs) != 0 {
		t.Errorf("%+v", b)
	}
	for _, m := range []string{"2025-01", "2027-01", "x"} {
		if b = c.board(DashboardQuery{Month: m}); b.Month != "2026-12" {
			t.Errorf("%s shows %s", m, b.Month)
		}
	}
	if b = c.board(DashboardQuery{Character: 1}); !b.Months[0].Partial || b.Months[1].Partial {
		t.Errorf("Zed alone: %+v", b.Months)
	}
	// Quiet months are there; what is older than a year is not, and says that the first is whole.
	c.records(1, "wallet_journal", entryAt(9, "bounty_prizes", 1, 0, 1, time.Date(2025, 12, 15, 0, 0, 0, 0, time.UTC)), entryAt(10, "bounty_prizes", 1, 0, 1, time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)))
	b = c.board(DashboardQuery{Character: 1})
	if len(b.Months) != 12 || b.Months[0].Key != "2026-01" || b.Months[0].Partial || b.Months[8].Income != 0 {
		t.Errorf("%+v", b.Months)
	}
}

func TestDashboard_NeverSynced(t *testing.T) {
	c := two(t)
	seedChar(t, c.st, 3, "New One")
	b := c.board(DashboardQuery{})
	if b.Wallet != 1050 || !b.HasWorth || len(b.Items) == 0 || len(b.Rows) != 3 || len(b.Notes) == 0 || !strings.Contains(strings.Join(b.Notes, ""), "New One") {
		t.Errorf("%+v", b)
	}
	c.m.averages = nil
	if b = c.board(DashboardQuery{}); b.HasWorth || b.Wallet != 1050 || !slices.Contains(b.Notes, noPrices) {
		t.Errorf("without prices: %+v", b)
	}
	if b, err := setup(t).deps().dashboard(ctx, DashboardQuery{}); err != nil || len(b.Characters) != 0 {
		t.Errorf("nobody: %+v %v", b, err)
	}
}

// slowEVE does not answer before the time is up.
type slowEVE struct {
	*fakeESI
	*fakeMarket
	asked atomic.Int32
	held  chan struct{} // as a request of somebody else's holds the prices
}

func (s *slowEVE) Names(ctx context.Context, _ int64, _ []int64) (map[int64]store.Name, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *slowEVE) Averages(ctx context.Context) (map[int32]float64, error) {
	s.asked.Add(1)
	<-s.held // whatever ctx says
	return nil, context.Canceled
}

func TestDashboard_SlowEVE(t *testing.T) {
	c := two(t)
	s := &slowEVE{fakeESI: c.f, fakeMarket: c.m, held: make(chan struct{})}
	defer close(s.held)
	d := c.deps()
	d.esi, d.market = s, &sharedAverages{Market: s}
	for range 20 { // pages that were left
		left, cancel := context.WithCancel(ctx)
		cancel()
		_ = d.averages(left)
	}
	began := time.Now()
	b, err := d.dashboard(ctx, DashboardQuery{})
	if took := time.Since(began); err != nil || took > 3*pageBudget || s.asked.Load() != 1 || b.Wallet != 1050 || len(b.Items) == 0 || !slices.Contains(b.Notes, noPrices) {
		t.Errorf("%v, asked %d: %+v %v", took, s.asked.Load(), b, err)
	}
	if _, err := setup(t).deps().dashboard(ctx, DashboardQuery{}); err != nil {
		t.Error(err)
	}
}

func TestDashboard_AveragesAgain(t *testing.T) {
	m := &fakeMarket{averages: map[int32]float64{1: 2}}
	s := &sharedAverages{Market: m}
	for _, want := range []float64{2, 3} { // the client keeps them, not this
		m.averages = map[int32]float64{1: want}
		if got, err := s.Averages(ctx); err != nil || got[1] != want {
			t.Errorf("%v %v", got, err)
		}
	}
}

func TestDashboard_Search(t *testing.T) {
	c := two(t)
	for q, want := range map[string]int{"RAVEN": 2 + 2, "mineral": 3, "perimeter": 3, "loot": 1, "nothing like it": 0} {
		// "raven" is the ship, its blueprint, and what is in the ship.
		if b := c.board(DashboardQuery{Search: q}); len(b.Items) != want || b.ItemsFound != want {
			t.Errorf("%s: %d %+v", q, b.ItemsFound, b.Items)
		}
	}
}

func TestDashboard_NotTheirs(t *testing.T) {
	c := two(t)
	if _, err := c.deps().dashboard(ctx, DashboardQuery{Character: 77}); !errors.Is(err, store.ErrNotFound) {
		t.Error(err)
	}
	if _, err := c.deps().route(ctx, Route{Characters: []int64{1, 77}, Destination: "Jita"}); !errors.Is(err, store.ErrNotFound) || len(c.writes()) != 0 {
		t.Error(err, c.writes())
	}
}

func travellers(t *testing.T) *caller {
	c := setupActions(t)
	seedChar(t, c.st, 2, "Abe")
	may(t, c.st, 2, perms.Options...)
	return c
}

func TestRoute_Several(t *testing.T) {
	for add, clears := range map[bool]string{false: "clear_other_waypoints=true", true: "clear_other_waypoints=false"} {
		c := travellers(t)
		got, err := c.deps().route(ctx, Route{Characters: []int64{1, 2, 1}, Destination: " jita ", Add: add})
		must(t, err)
		if len(got) != 2 || got[0] != (RouteResult{Character: "Zed", To: "Jita", State: store.ActionDone}) || got[1].Character != "Abe" {
			t.Errorf("%+v", got)
		}
		w := c.writes()
		if len(w) != 2 || !strings.Contains(w[0], clears) || !strings.Contains(w[0], "add_to_beginning=false") || !strings.Contains(w[0], "destination_id=30000142") {
			t.Errorf("%v", w)
		}
	}
}

func TestRoute_ByPlace(t *testing.T) {
	c := travellers(t)
	must(t, c.st.PutNames(ctx, []store.Name{{ID: citadel, Name: "Trade\u202e Hub", Category: "structure", UpdatedAt: t0}, {ID: 11, Name: "Kim", Category: "character", UpdatedAt: t0}}))
	got, err := c.deps().route(ctx, Route{Characters: []int64{1}, Place: citadel, Destination: "Jita"})
	must(t, err)
	if len(got) != 1 || got[0].State != store.ActionDone || strings.Contains(got[0].To, "\u202e") || !strings.Contains(c.writes()[0], "destination_id=1000000000001") {
		t.Errorf("%+v %v", got, c.writes())
	}
	c.f.names[12345] = store.Name{Name: "Not asked for", Category: "structure"}
	for _, id := range []int64{11, 2004, -1, 12345} {
		c.f.calls = nil
		got, err = c.deps().route(ctx, Route{Characters: []int64{1}, Place: id})
		if err != nil || got[0].Problem == "" || got[0].State != "" || len(c.writes()) != 0 {
			t.Errorf("%d: %+v %v", id, got, err)
		}
	}
}

func TestRoute_Planet(t *testing.T) {
	c := travellers(t)
	must(t, c.ref.ReplaceRef(ctx, "p", store.RefData{Systems: []store.RefSystem{{ID: jitaID, Name: "Jita"}, {ID: 5, Name: "New Eden"}, {ID: 6, Name: "New Eden I"}},
		Planets: []store.RefPlanet{{ID: 40, SystemID: jitaID, Number: 4}, {ID: 41, SystemID: 5, Number: 1}}, Moons: []store.RefMoon{{ID: 50, PlanetID: 40, Number: 4}}}))
	for typed, near := range map[string]string{"jita iv": "Jita IV", "Jita 4": "Jita IV", " JITA IV - moon 4 ": "Jita IV - Moon 4"} {
		c.f.calls = nil
		got, err := c.deps().route(ctx, Route{Characters: []int64{1, 2}, Destination: typed})
		must(t, err)
		if got[0] != (RouteResult{Character: "Zed", To: "Jita", State: store.ActionDone, For: near}) || got[1].For != near || len(c.writes()) != 2 || !strings.Contains(c.writes()[0], "destination_id=30000142") {
			t.Errorf("%s: %+v %v", typed, got, c.writes())
		}
	}
	for _, typed := range []string{"Jita IX", "Jita IV - Moon 5", "Jita IV - Asteroid Belt 1", "Jita IV - Asteroid Belt 0", "Nowhere IV", "New Eden I"} { // the last is a system, which this EVE does not know
		c.f.calls = nil
		got, err := c.deps().route(ctx, Route{Characters: []int64{1}, Destination: typed})
		if err != nil || !got[0].NoSuchPlace || len(c.writes()) != 0 {
			t.Errorf("%s: %+v %v %v", typed, got, c.writes(), err)
		}
	}
}

func TestRoute_StructuresOfOneName(t *testing.T) {
	c := travellers(t)
	c.f.names[citadel] = store.Name{Name: "Home", Category: "structure", SystemID: jitaID}
	c.f.names[hiddenOne] = store.Name{Name: "Home", Category: "structure", SystemID: perimeter}
	c.f.names[jitaID], c.f.names[perimeter] = store.Name{Name: "Jita"}, store.Name{Name: "Perimeter"}
	abes := hiddenOne
	c.f.answer = func(_, path string, _ any) (string, error) {
		switch {
		case strings.HasPrefix(path, "/characters/1/search?categories=structure"):
			return `{"structure":[1000000000001]}`, nil
		case strings.HasPrefix(path, "/characters/2/search?categories=structure") && abes != 0:
			return fmt.Sprintf(`{"structure":[%d]}`, abes), nil
		}
		return `{}`, nil
	}
	r := Route{Characters: []int64{1, 2}, Destination: "Home"}
	got, err := c.deps().route(ctx, r)
	if err != nil || len(c.writes()) != 0 || !got[0].NoSuchPlace || !got[1].NoSuchPlace || got[0].State != "" {
		t.Errorf("%+v %v %v", got, c.writes(), err)
	}
	found, _, err := c.deps().find(ctx, []int64{1, 2}, "Home")
	if err != nil || len(found) != 2 || found[0].System == found[1].System || found[0].System == "" {
		t.Errorf("not to be told apart: %+v %v", found, err)
	}
	// One sees both, the other only one.
	both := c.f.answer
	c.f.answer = func(method, path string, body any) (string, error) {
		if strings.HasPrefix(path, "/characters/1/search?categories=structure") {
			return `{"structure":[1000000000001,1000000000002]}`, nil
		}
		return both(method, path, body)
	}
	for _, order := range [][]int64{{1, 2}, {2, 1}} {
		c.f.calls = nil
		got, err = c.deps().route(ctx, Route{Characters: order, Destination: "Home"})
		if err != nil || len(c.writes()) != 0 || !got[0].NoSuchPlace || !got[1].NoSuchPlace {
			t.Errorf("%v: %+v %v %v", order, got, c.writes(), err)
		}
	}
	c.f.answer = both
	// Whoever does not see it can still be sent to the one the other sees.
	for _, abes = range []int{0, citadel} {
		c.f.calls = nil
		if got, err = c.deps().route(ctx, r); err != nil || got[0].State != store.ActionDone || got[1].State != store.ActionDone || got[1].Problem != "" || got[1].NoSuchPlace || len(c.writes()) != 2 {
			t.Errorf("%d: %+v %v", abes, got, err)
		}
	}
}

func TestDashboard_Find(t *testing.T) {
	c := travellers(t)
	many := []string{}
	for i := range 150 {
		id := 70000 + i
		many = append(many, fmt.Sprint(id))
		c.f.names[int64(id)] = store.Name{Name: fmt.Sprintf("Many %03d", i), Category: "station"}
	}
	c.f.names[jitaID], c.f.names[stationID] = store.Name{Name: "Jita", Category: "solar_system"}, store.Name{Name: "Jita IV\u202e - Moon 4", Category: "station"}
	c.f.answer = func(_, path string, _ any) (string, error) {
		u, err := url.Parse(path)
		must(t, err)
		q := u.Query()
		switch who := strings.Split(u.Path, "/")[2]; {
		case q.Get("strict") != "false":
			t.Error("not a part of a name:", path)
		case q.Get("search") == "many" && q.Get("categories") == "station":
			return `{"station":[` + strings.Join(many, ",") + `]}`, nil
		case q.Get("search") != "jita & co":
		case q.Get("categories") == "solar_system":
			return `{"solar_system":[30000142]}`, nil
		case q.Get("categories") == "station":
			return `{"station":[60003760]}`, nil
		case who == "2":
			return `{"structure":[1000000000001,1000000000002]}`, nil // Abe sees one more
		default:
			return `{"structure":[1000000000001]}`, nil
		}
		return `{}`, nil
	}
	got, more, err := c.deps().find(ctx, []int64{1, 2}, " jita & co ")
	must(t, err)
	var ids []int64
	for _, p := range got {
		ids = append(ids, p.ID)
	}
	if more || !slices.Equal(ids, []int64{jitaID, stationID, citadel, hiddenOne}) || got[1].Name != "Jita IV - Moon 4" || got[0].Kind != "solar system" {
		t.Errorf("%v %+v", more, got)
	}
	if got, more, err = c.deps().find(ctx, nil, "many"); err != nil || !more || len(got) != 100 {
		t.Errorf("%d %v %v", len(got), more, err)
	}
	c.f.calls = nil
	if got, _, err = c.deps().find(ctx, nil, "ji"); err != nil || len(got) != 0 || len(c.f.calls) != 0 {
		t.Errorf("too short: %+v %v", got, err)
	}
	if got, _, err = c.deps().find(ctx, []int64{77}, "jita & co"); err != nil || len(got) != 0 || len(c.f.calls) != 0 {
		t.Errorf("not theirs: %+v %v", got, err)
	}
	c.f.answer = nil // EVE does not answer
	if got, more, err = c.deps().find(ctx, nil, "jita & co"); err != nil || !more || len(got) != 0 {
		t.Errorf("no answer: %+v %v %v", got, more, err)
	}
}

// Whether a belt exists is not known, so its system is only offered.
func TestDashboard_FindBelt(t *testing.T) {
	c := travellers(t)
	must(t, c.ref.ReplaceRef(ctx, "p", store.RefData{Systems: []store.RefSystem{{ID: jitaID, Name: "Jita"}}, Planets: []store.RefPlanet{{ID: 40, SystemID: jitaID, Number: 4}}}))
	c.f.answer = func(string, string, any) (string, error) { return `{}`, nil }
	for text, want := range map[string]int{"Jita IV - Asteroid Belt 1": 1, "jita 4": 1, "Jita IX - Asteroid Belt 1": 0} {
		got, _, err := c.deps().find(ctx, nil, text)
		if err != nil || len(got) != want || want == 1 && (got[0].ID != jitaID || got[0].Name != "Jita") {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	// What is offered can be chosen, though no name of it is stored.
	if names, err := c.st.Names(ctx, []int64{jitaID}); err != nil || len(names) != 0 {
		t.Fatalf("%+v %v", names, err)
	}
	c.f.calls = nil
	got, err := c.deps().route(ctx, Route{Characters: []int64{1}, Place: jitaID})
	must(t, err)
	if w := c.writes(); len(got) != 1 || got[0].State != store.ActionDone || got[0].To != "Jita" || len(w) != 1 || !strings.Contains(w[0], "destination_id=30000142") {
		t.Errorf("%+v %v", got, w)
	}
}

func TestDashboard_FindAsTheNext(t *testing.T) {
	c := travellers(t)
	c.f.names[jitaID] = store.Name{Name: "Jita", Category: "solar_system"}
	c.f.answer = func(_, path string, _ any) (string, error) {
		switch {
		case strings.HasPrefix(path, "/characters/1/") && !strings.Contains(path, "structure"):
			return "", &esi.StatusError{Status: 403}
		case strings.Contains(path, "categories=solar_system"):
			return `{"solar_system":[30000142]}`, nil
		}
		return `{}`, nil
	}
	if got, more, err := c.deps().find(ctx, []int64{1, 2}, "jita"); err != nil || more || len(got) != 1 {
		t.Errorf("%+v %v %v", got, more, err)
	}
	if got, more, err := c.deps().find(ctx, []int64{1}, "jita"); err != nil || !more || len(got) != 0 {
		t.Errorf("Zed alone: %+v %v %v", got, more, err)
	}
}

// forgetful does not tell names the first time it is asked.
type forgetful struct {
	*fakeESI
	asked int
}

func (f *forgetful) Names(ctx context.Context, id int64, ids []int64) (map[int64]store.Name, error) {
	if len(ids) > 0 {
		f.asked++
	}
	if f.asked == 1 {
		return nil, context.DeadlineExceeded
	}
	return f.fakeESI.Names(ctx, id, ids)
}

func TestDashboard_FindWithoutNames(t *testing.T) {
	c := travellers(t)
	c.f.names[jitaID] = store.Name{Name: "Jita", Category: "solar_system"}
	c.f.answer = func(_, path string, _ any) (string, error) {
		if strings.Contains(path, "categories=solar_system") {
			return `{"solar_system":[30000142]}`, nil
		}
		return `{}`, nil
	}
	for _, who := range [][]int64{{1}, {1, 2}} {
		d := c.deps()
		d.esi = &forgetful{fakeESI: c.f}
		got, more, err := d.find(ctx, who, "jita")
		if err != nil || more != (len(who) == 1) || len(got) != len(who)-1 {
			t.Errorf("%v: %+v %v %v", who, got, more, err)
		}
	}
}

func TestDashboard_Places(t *testing.T) {
	c := two(t)
	b := c.board(DashboardQuery{Search: "raven"}) // the search is for items only
	var names []string
	for _, p := range b.Places {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"Jita (in space)", "Jita IV - Moon 4", "Tranquility Trading"}) || b.Places[2].ID != citadel || b.Places[2].Value < 2e8 || b.Places[2].System != "Perimeter" {
		t.Errorf("%+v", b.Places)
	}
	if b = c.board(DashboardQuery{Character: 2}); len(b.Places) != 1 {
		t.Errorf("Abe's: %+v", b.Places)
	}
}

func TestRoute_PartlyFails(t *testing.T) {
	c := travellers(t)
	c.f.answer = func(method, path string, body any) (string, error) {
		if strings.HasPrefix(path, "/ui/") {
			return "", &esi.StatusError{Status: 403, Body: `{"error":"no"}`}
		}
		return eveKnows(method, path, body)
	}
	may(t, c.st, 2) // Abe's switch is off
	got, err := c.deps().route(ctx, Route{Characters: []int64{1, 2}, Destination: "Jita"})
	must(t, err)
	if got[0].State != store.ActionFailed || !strings.Contains(got[0].Problem, "EVE refused it (HTTP 403): no") || got[1].State != "" || !strings.Contains(got[1].Problem, "turned off") || len(c.writes()) != 1 {
		t.Errorf("%+v %v", got, c.writes())
	}
	got, err = c.deps().route(ctx, Route{Characters: []int64{1}, Destination: "Nowhere At All"})
	if err != nil || !strings.Contains(got[0].Problem, "Nowhere At All") {
		t.Errorf("%+v %v", got, err)
	}
}

func TestDashboard_WhoCanBeSent(t *testing.T) {
	c := travellers(t)
	may(t, c.st, 2)
	b := c.board(DashboardQuery{})
	for _, ch := range b.Characters {
		if (ch.Blocked == "") != (ch.ID == 1) {
			t.Errorf("%+v", ch)
		}
	}
}
