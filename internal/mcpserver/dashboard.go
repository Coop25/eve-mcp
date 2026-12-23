package mcpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Coop25/eve-mcp/internal/accounts"
	"github.com/Coop25/eve-mcp/internal/actions"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	dashboardMonths = 12
	dashboardItems  = 25
	dashboardFlows  = 6
	monthKey        = "2006-01"
)

// Dashboards is what the panel's dashboard shows and does, worked out as the
// tools do it.
type Dashboards struct {
	ref    RefData
	esi    ESI
	market Market
	lim    *limits
	now    func() time.Time
	log    *slog.Logger
}

func NewDashboards(ref RefData, e ESI, m Market, lim *Limits, now func() time.Time, log *slog.Logger) *Dashboards {
	return &Dashboards{ref: ref, esi: e, market: &sharedAverages{Market: m}, lim: lim, now: now, log: log}
}

// enter waits for a turn on a user's data. ctx ends when the user is stopped.
func (x *Dashboards) enter(ctx context.Context, sp *accounts.Space) (*deps, context.Context, func(), error) {
	ctx, release := sp.Bind(ctx)
	leave, ok := x.lim.enter(ctx, sp.UserID())
	if !ok {
		release()
		return nil, ctx, nil, ctx.Err()
	}
	d := &deps{st: sp.Store, ref: x.ref, esi: boundESI{x.esi, sp, x.lim, x.now}, market: x.market, now: x.now, log: x.log}
	return d, ctx, func() { leave(); release() }, nil
}

// Show is the dashboard from what is stored. A character that is not the
// user's is store.ErrNotFound.
func (x *Dashboards) Show(ctx context.Context, sp *accounts.Space, q DashboardQuery) (Dashboard, error) {
	d, ctx, leave, err := x.enter(ctx, sp)
	if err != nil {
		return Dashboard{}, err
	}
	defer leave()
	return d.dashboard(ctx, q)
}

// SetRoute sends characters somewhere and tells for each what came of it. If
// one is not the user's, it is store.ErrNotFound and nobody is sent.
func (x *Dashboards) SetRoute(ctx context.Context, sp *accounts.Space, r Route) ([]RouteResult, error) {
	d, ctx, leave, err := x.enter(ctx, sp)
	if err != nil {
		return nil, err
	}
	defer leave()
	return d.route(ctx, r)
}

// DashboardQuery is what to show.
type DashboardQuery struct {
	Character int64  // 0 for all
	Month     string // such as 2026-12; this month when it is not one shown
	Search    string // in items' names, groups and places
}

// Dashboard is all of the page. Amounts are ISK.
type Dashboard struct {
	Characters []DashboardCharacter // all the user has
	Rows       []DashboardRow       // of those chosen

	Worth, Change       float64 // Change is over 30 days
	HasWorth, HasChange bool
	Wallet              float64
	HasWallet           bool
	Income, Spending    float64 // of Month
	Month               string
	Months              []DashboardMonth // the oldest first
	Sources, Costs      []DashboardFlow  // of Month, the biggest first
	Items               []DashboardItem  // the most valuable first
	ItemsFound          int
	ItemsValue          float64
	Places              []DashboardPlace // where those chosen have items, by name
	Notes               []string
	AsOf                time.Time // of the oldest data; zero when there is none
}

type DashboardCharacter struct {
	ID      int64
	Name    string
	Blocked string // why it can't be sent anywhere
}

type DashboardRow struct {
	Name                            string
	Worth, Wallet, Income, Spending float64
	HasWorth, HasWallet             bool
}

type DashboardMonth struct {
	Key              string
	Income, Spending float64
	Partial          bool // a character's history begins in it
}

type DashboardFlow struct {
	Type   string
	Amount float64
}

type DashboardItem struct {
	Item, Character, Location, System, In string
	Quantity                              int64
	Value                                 float64
	Copy                                  bool  // of a blueprint
	Place                                 int64 // to send somebody to, or 0
}

// DashboardPlace is somewhere to send characters.
type DashboardPlace struct {
	ID                 int64
	Name, System, Kind string  // Kind in words, such as solar system
	Value              float64 // of what is there
}

// pageBudget is how long the page waits for EVE at most, once for prices and
// once for names. What is missing then is there the next time.
const pageBudget = 4 * time.Second

// quickESI brings nothing up to date and looks names up only for so long.
type quickESI struct {
	asStored
	until time.Time
}

func (q quickESI) Names(ctx context.Context, charID int64, ids []int64) (map[int64]store.Name, error) {
	ctx, cancel := context.WithDeadline(ctx, q.until)
	defer cancel()
	return q.asStored.Names(ctx, charID, ids)
}

// pricedMarket has the average prices already.
type pricedMarket struct {
	Market
	averages map[int32]float64
}

func (m pricedMarket) Averages(context.Context) (map[int32]float64, error) { return m.averages, nil }

// sharedAverages asks for average prices once for all who wait for them. Each
// waits as long as it likes; asking goes on for the next page, since a request
// under way, somebody else's too, can't be waited for with a deadline.
type sharedAverages struct {
	Market

	mu    sync.Mutex
	under *averagesCall // nil when nobody asks
}

type averagesCall struct {
	done chan struct{} // closed when the rest is set
	m    map[int32]float64
	err  error
}

func (s *sharedAverages) Averages(ctx context.Context) (map[int32]float64, error) {
	s.mu.Lock()
	c := s.under
	if c == nil {
		c = &averagesCall{done: make(chan struct{})}
		s.under = c
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshBudget)
			defer cancel()
			c.m, c.err = s.Market.Averages(ctx)
			s.mu.Lock()
			s.under = nil
			s.mu.Unlock()
			close(c.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-c.done:
		return c.m, c.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *deps) dashboard(ctx context.Context, q DashboardQuery) (Dashboard, error) {
	var out Dashboard
	all, err := d.st.ListCharacters(ctx)
	if err != nil {
		return out, err
	}
	kind := (&actions.Waypoint{}).Kind()
	mine := map[int64]bool{}
	var chosen []store.Character
	for _, c := range all {
		mine[c.ID] = true
		out.Characters = append(out.Characters, DashboardCharacter{c.ID, security.Sanitize(c.Name), actions.Blocked(c, kind)})
		if q.Character == 0 || q.Character == c.ID {
			chosen = append(chosen, c)
		}
	}
	if q.Character != 0 && len(chosen) == 0 {
		return out, store.ErrNotFound
	}
	if len(chosen) == 0 {
		return out, nil
	}
	quick := *d
	pctx, cancel := context.WithTimeout(ctx, pageBudget)
	quick.market = pricedMarket{d.market, d.averages(pctx)}
	cancel()
	quick.esi = quickESI{asStored{d.esi}, time.Now().Add(pageBudget)}
	d = &quick
	// has says whether there is data of a character, and notes why not.
	has := func(c store.Character, endpoints ...string) (bool, error) {
		at, err := d.synced(ctx, c, endpoints...)
		if err != nil {
			return false, out.note(err)
		}
		if out.AsOf.IsZero() || at.Before(out.AsOf) {
			out.AsOf = at
		}
		return true, nil
	}

	thisMonth := monthOf(d.now())
	first := thisMonth.AddDate(0, 1-dashboardMonths, 0)
	type flows struct{ in, out map[string]float64 }
	months := map[time.Time]flows{} // by type
	rows := make([]map[time.Time]DashboardRow, len(chosen))
	oldest := thisMonth
	partial := map[time.Time]bool{} // months in which somebody's history begins
	worths, changes := 0, 0
	var owners []store.Character
	for i, c := range chosen {
		row := DashboardRow{Name: security.Sanitize(c.Name)}
		rows[i] = map[time.Time]DashboardRow{}
		if ok, err := has(c, "wallet"); err != nil {
			return out, err
		} else if ok {
			if row.Wallet, err = storedDoc[float64](ctx, d, c.ID, "wallet"); err != nil {
				return out, err
			}
			row.HasWallet, out.HasWallet = true, true
			out.Wallet += row.Wallet
		}
		n, at, err := d.storedNetWorth(ctx, c)
		if err == nil {
			if out.AsOf.IsZero() || at.Before(out.AsOf) {
				out.AsOf = at
			}
			row.Worth, row.HasWorth = isk(n.Total), true
			out.Worth += n.Total
			worths++
			h, err := d.worthHistory(ctx, c.ID, 30)
			if err != nil {
				return out, err
			}
			if then, ok := worthOn(h, syncer.Day(d.now())-30); ok {
				out.Change += n.Total - then
				changes++
			}
		} else if err := out.note(err); err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, row)

		if ok, err := has(c, "wallet_journal"); err != nil {
			return out, err
		} else if ok {
			// A month more than is shown tells whether the first is whole.
			list, err := recordsAs[esidata.JournalEntry](ctx, d, c.ID, "wallet_journal", first.AddDate(0, -1, 0))
			if err != nil {
				return out, err
			}
			begins := time.Time{}
			for _, j := range list {
				m := monthOf(j.Date)
				if begins.IsZero() || m.Before(begins) {
					begins = m
				}
				other := j.SecondPartyID
				if other == c.ID {
					other = j.FirstPartyID
				}
				typ := strings.ReplaceAll(security.Sanitize(j.RefType), "_", " ")
				if j.RefType == "player_donation" && other != c.ID && mine[other] {
					if q.Character == 0 {
						continue // from one pocket to the other
					}
					typ = ownTransfer
				}
				if m.Before(first) || m.After(thisMonth) {
					continue
				}
				if months[m].in == nil {
					months[m] = flows{map[string]float64{}, map[string]float64{}}
				}
				r := rows[i][m]
				if j.Amount > 0 {
					months[m].in[typ] += j.Amount
					r.Income += j.Amount
				} else if j.Amount < 0 {
					months[m].out[typ] -= j.Amount
					r.Spending -= j.Amount
				}
				rows[i][m] = r
			}
			if !begins.IsZero() && !begins.Before(first) {
				partial[begins] = true
			}
			if !begins.IsZero() && begins.Before(oldest) {
				oldest = begins
			}
		}
		if ok, err := has(c, "assets"); err != nil {
			return out, err
		} else if ok {
			owners = append(owners, c)
		}
	}
	out.Worth, out.Change, out.Wallet = isk(out.Worth), isk(out.Change), isk(out.Wallet)
	out.HasWorth, out.HasChange = worths > 0, worths > 0 && changes == worths

	if oldest.Before(first) {
		oldest = first
	}
	shown := thisMonth
	for m := oldest; !m.After(thisMonth); m = m.AddDate(0, 1, 0) {
		if m.Format(monthKey) == q.Month {
			shown = m
		}
		out.Months = append(out.Months, DashboardMonth{Key: m.Format(monthKey), Income: isk(sum(months[m].in)), Spending: isk(sum(months[m].out)), Partial: partial[m]})
	}
	out.Month = shown.Format(monthKey)
	out.Income, out.Spending = isk(sum(months[shown].in)), isk(sum(months[shown].out))
	out.Sources, out.Costs = biggest(months[shown].in), biggest(months[shown].out)
	for i := range out.Rows {
		out.Rows[i].Income, out.Rows[i].Spending = isk(rows[i][shown].Income), isk(rows[i][shown].Spending)
	}
	slices.SortStableFunc(out.Rows, func(a, b DashboardRow) int { return cmp.Compare(b.Worth, a.Worth) })
	return out, d.dashboardItems(ctx, &out, owners, q.Search)
}

// note keeps what the user may read; any other error is returned.
func (b *Dashboard) note(err error) error {
	var ue userError
	if !errors.As(err, &ue) {
		return err
	}
	if !slices.Contains(b.Notes, ue.Error()) {
		b.Notes = append(b.Notes, ue.Error())
	}
	return nil
}

// monthOf is the beginning of a time's month in EVE time.
func monthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func sum(m map[string]float64) (s float64) {
	for _, v := range m {
		s += v
	}
	return s
}

// biggest are the biggest amounts, with the rest as one.
func biggest(m map[string]float64) []DashboardFlow {
	var l []DashboardFlow
	for t, v := range m {
		l = append(l, DashboardFlow{t, isk(v)})
	}
	slices.SortFunc(l, func(a, b DashboardFlow) int {
		return cmp.Or(cmp.Compare(b.Amount, a.Amount), cmp.Compare(a.Type, b.Type))
	})
	if len(l) > dashboardFlows {
		rest := DashboardFlow{Type: "everything else"}
		for _, f := range l[dashboardFlows-1:] {
			rest.Amount += f.Amount
		}
		l = append(l[:dashboardFlows-1], rest)
	}
	return l
}

func (d *deps) dashboardItems(ctx context.Context, out *Dashboard, owners []store.Character, search string) error {
	all, err := d.stacks(ctx, owners, d.averages(ctx))
	if err != nil {
		return err
	}
	groups := map[int32]string{}
	if strings.TrimSpace(search) != "" {
		var ids []int32
		for _, s := range all {
			ids = append(ids, s.typeID)
		}
		slices.Sort(ids)
		types, err := d.ref.Types(ctx, slices.Compact(ids))
		if err != nil {
			return err
		}
		for id, t := range types {
			groups[id] = security.Sanitize(t.GroupName)
		}
	}
	places := map[int64]*DashboardPlace{}
	for _, s := range all {
		kind := targetKinds[s.place.Kind]
		if kind == "" {
			continue
		}
		if places[s.at] == nil {
			places[s.at] = &DashboardPlace{ID: s.at, Name: s.place.Name, System: s.place.System, Kind: kind}
		}
		places[s.at].Value += s.value
	}
	for _, p := range places {
		p.Value = isk(p.Value)
		out.Places = append(out.Places, *p)
	}
	slices.SortFunc(out.Places, func(a, b DashboardPlace) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })

	found := map[stack]*DashboardItem{}
	for _, s := range all {
		if !contains(s.item, search) && !contains(groups[s.typeID], search) && !s.place.matches(search) && !contains(s.in, search) {
			continue
		}
		k := s
		k.qty, k.value = 0, 0
		i := found[k]
		if i == nil {
			i = &DashboardItem{Item: s.item, Character: s.char, Location: s.place.Name, System: s.place.System, In: s.in, Copy: s.isCopy}
			if targetKinds[s.place.Kind] != "" {
				i.Place = s.at
			}
			found[k] = i
		}
		i.Quantity += s.qty
		i.Value += s.value
		out.ItemsValue += s.value
	}
	for _, i := range found {
		i.Value = isk(i.Value)
		out.Items = append(out.Items, *i)
	}
	slices.SortFunc(out.Items, func(a, b DashboardItem) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Item, b.Item), cmp.Compare(b.Quantity, a.Quantity), cmp.Compare(a.Character, b.Character),
			cmp.Compare(a.Location, b.Location), cmp.Compare(a.In, b.In))
	})
	out.ItemsValue, out.ItemsFound = isk(out.ItemsValue), len(out.Items)
	out.Items, _ = capped(out.Items, dashboardItems)
	return nil
}

// targetKinds are the places the autopilot can be set to, by EVE's category.
var targetKinds = map[string]string{"station": actions.Station, "structure": actions.Structure, "solar_system": actions.System}

// Route is where to send which characters.
type Route struct {
	Characters  []int64
	Place       int64  // of an item; goes before Destination
	Destination string // exact name of a solar system, planet, moon, station or structure
	Add         bool   // after the waypoints there are, instead of replacing them
}

// RouteResult is what came of it for one character.
type RouteResult struct {
	Character, To string
	State         string // done, failed or unknown, as in store; "" when nothing was tried
	Problem       string
	For           string // what was asked for, when the route can only lead to its system, To
	NoSuchPlace   bool   // nothing was sent, since the name was not found
}

func (d *deps) route(ctx context.Context, r Route) ([]RouteResult, error) {
	var chars []store.Character
	for _, id := range r.Characters {
		if slices.ContainsFunc(chars, func(c store.Character) bool { return c.ID == id }) {
			continue
		}
		c, err := d.st.GetCharacter(ctx, id)
		if err != nil {
			return nil, err
		}
		chars = append(chars, c)
	}
	out := make([]RouteResult, len(chars))
	kind := (&actions.Waypoint{}).Kind()
	var to actions.Target
	var planet string
	unclear := false
	for i, c := range chars { // all of them before anybody is sent
		out[i] = RouteResult{Character: security.Sanitize(c.Name), Problem: actions.Blocked(c, kind)}
		if out[i].Problem != "" {
			continue
		}
		// Not every character may see every structure, and what one sees by a
		// name can be another than what the next one sees.
		if to.ID == 0 || r.Place == 0 && to.Type == actions.Structure {
			t, near, err := d.whereTo(ctx, c, r)
			if err != nil {
				out[i].Problem, out[i].NoSuchPlace = d.explain(err), r.Place == 0 && errors.As(err, new(userError))
				unclear = unclear || errors.As(err, new(ambiguous))
				continue
			}
			unclear = unclear || to.ID != 0 && to.ID != t.ID
			if to.ID == 0 {
				to, planet = t, near
			}
		}
	}
	var wg sync.WaitGroup
	for i, c := range chars {
		if actions.Blocked(c, kind) != "" || to.ID == 0 {
			continue
		}
		if unclear {
			out[i].Problem, out[i].NoSuchPlace = "There are different structures called "+to.Name+", so it is not clear which is meant. Nothing was sent.", true
			continue
		}
		where := to
		out[i].For, out[i].NoSuchPlace = planet, false
		wg.Go(func() {
			did, err := d.do(ctx, c, &actions.Waypoint{To: where, ClearOthers: !r.Add})
			out[i].To, out[i].State, out[i].Problem = where.Name, did.State, did.Result
			if err != nil && did.State == "" {
				out[i].Problem = d.explain(err)
			} else if err != nil && d.log != nil {
				d.log.Error("what came of a waypoint was not stored", "err", err)
			}
		})
	}
	wg.Wait()
	return out, nil
}

// explain is an error for the user to read; nothing was sent.
func (d *deps) explain(err error) string {
	var ue userError
	if errors.As(err, &ue) {
		return ue.Error()
	}
	if d.log != nil {
		d.log.Error("route not set", "err", err)
	}
	return "Something went wrong on this server; nothing was sent."
}

// whereTo finds the place. near is the name of a planet or moon in it, when that
// was asked for: EVE has routes only to systems, stations and structures.
func (d *deps) whereTo(ctx context.Context, c store.Character, r Route) (to actions.Target, near string, err error) {
	if r.Place != 0 {
		// Every place the page offers has a stored name, or is a system of the
		// reference data. EVE is not asked, or made-up IDs would lead to
		// questions that nothing counts (SEC-99).
		names, err := d.st.Names(ctx, []int64{r.Place})
		if err != nil {
			return to, "", err
		}
		n := names[r.Place]
		if kind := targetKinds[n.Category]; kind != "" && n.Name != "" {
			return actions.Target{ID: r.Place, Name: security.Sanitize(n.Name), Type: kind}, "", nil
		}
		systems, err := d.ref.Systems(ctx, []int64{r.Place})
		if err != nil {
			return to, "", err
		}
		if s := systems[r.Place]; s.Name != "" {
			return actions.Target{ID: r.Place, Name: security.Sanitize(s.Name), Type: actions.System}, "", nil
		}
		return to, "", userError("that place is not known here; try its exact name instead")
	}
	name, err := actions.OneLine("a name", r.Destination, 100)
	if err != nil {
		return to, "", problem(err)
	}
	if _, is, err := d.ref.SystemByName(ctx, name); err != nil {
		return to, "", err
	} else if !is {
		system, planet, checked, ok, err := d.ref.PlanetByName(ctx, name)
		if err != nil {
			return to, "", err
		}
		if ok && checked {
			return actions.Target{ID: system.ID, Name: security.Sanitize(system.Name), Type: actions.System}, security.Sanitize(planet), nil
		}
	}
	to, err = d.destination(ctx, c, name)
	return to, "", err
}

// Find lists places with a text in their name, as these characters can see
// them, or any one of the user's when there are none. more says that not all
// are listed.
func (x *Dashboards) Find(ctx context.Context, sp *accounts.Space, chars []int64, text string) (found []DashboardPlace, more bool, err error) {
	d, ctx, leave, err := x.enter(ctx, sp)
	if err != nil {
		return nil, false, err
	}
	defer leave()
	return d.find(ctx, chars, text)
}

const (
	minFind = 3 // letters; EVE wants as many
	// findPlaces and findStructures are how many to list; the name of each
	// structure is a question of its own.
	findPlaces     = 100
	findStructures = 20
)

func (d *deps) find(ctx context.Context, ids []int64, text string) (found []DashboardPlace, more bool, err error) {
	text, err = actions.OneLine("a name", text, 100)
	if err != nil || len([]rune(text)) < minFind {
		return nil, false, nil
	}
	all, err := d.st.ListCharacters(ctx)
	if err != nil {
		return nil, false, err
	}
	var chars []store.Character
	for _, c := range all {
		if c.TokenStatus != store.TokenRevoked && (len(ids) == 0 && len(chars) == 0 || slices.Contains(ids, c.ID)) {
			chars = append(chars, c)
		}
	}
	seen := map[int64]bool{}
	// A planet, moon or belt is offered as its system.
	system, _, _, ok, err := d.ref.PlanetByName(ctx, text)
	if err != nil {
		return nil, false, err
	}
	if ok && len(chars) > 0 {
		seen[system.ID] = true
		found = append(found, DashboardPlace{ID: system.ID, Name: security.Sanitize(system.Name), Kind: actions.System})
	}
	answered := map[string]bool{} // systems and stations are the same for everybody
	failed := map[string]bool{}
	for _, c := range chars {
		for _, category := range []string{"solar_system", "station", "structure"} {
			if answered[category] && category != "structure" {
				continue
			}
			var got map[string][]int64
			path := fmt.Sprintf("/characters/%d/search?categories=%s&strict=false&search=%s", c.ID, category, url.QueryEscape(text))
			if err := d.read(ctx, c, "", scopeSearch, path, "nothing found", &got); err != nil {
				if !errors.As(err, new(userError)) {
					return nil, false, err
				}
				if category == "structure" {
					more = true
				}
				failed[category] = true
				continue
			}
			list := slices.DeleteFunc(got[category], func(id int64) bool { return seen[id] })
			slices.Sort(list)
			most := findPlaces
			if category == "structure" {
				most = findStructures
			}
			list, left := capped(list, most)
			more = more || left > 0
			names := d.lookUp(ctx, c.ID, list)
			var in []int64
			for _, n := range names {
				if n.SystemID > 0 {
					in = append(in, n.SystemID)
				}
			}
			systems := d.lookUp(ctx, c.ID, in)
			whole := true
			for _, id := range list {
				if n := security.Sanitize(names[id].Name); n != "" {
					seen[id] = true
					found = append(found, DashboardPlace{ID: id, Name: n, System: security.Sanitize(systems[names[id].SystemID].Name), Kind: targetKinds[category]})
				} else {
					whole = false
				}
			}
			switch {
			case whole:
				answered[category] = true
			case category == "structure":
				more = true
			default: // the next character may get the names
				failed[category] = true
			}
		}
	}
	for category := range failed {
		more = more || !answered[category]
	}
	order := []string{actions.System, actions.Station, actions.Structure}
	slices.SortFunc(found, func(a, b DashboardPlace) int {
		return cmp.Or(cmp.Compare(slices.Index(order, a.Kind), slices.Index(order, b.Kind)), cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return found, more, nil
}
