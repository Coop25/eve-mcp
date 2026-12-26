package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	maxDays = 3650
	// assetSafety is a location of EVE's that has no name.
	assetSafety = 2004
	// playerPlace is where the IDs of player structures begin.
	playerPlace = 1_000_000_000_000
	noPrices    = "EVE's average prices are not available right now, so values are missing"
)

// moneyTools are about assets, wallet, orders, contracts and prices.
func (d *deps) moneyTools() []tool {
	return []tool{
		newTool("get_net_worth", "Get what my characters are worth in ISK, in total and by part (wallet, assets, sell orders, buy order escrow, items in open contracts), "+
			"how it changed over 1, 7 and 30 days, and optionally its daily history. Assets count at EVE's average price.",
			Public, guarded(d, "get_net_worth", d.getNetWorth)),
		newTool("search_assets", "Find where my characters keep items: station or structure, the ship or container they are in, quantity and value, with sums per item. "+
			"Filter by item or group name and by place. Items in sell orders and contracts are not among the assets.",
			Public, guarded(d, "search_assets", d.searchAssets)),
		newTool("get_asset_summary", "Get an overview of my characters' assets: value per location and the most valuable items. Use search_assets to look for something.",
			Public, guarded(d, "get_asset_summary", d.getAssetSummary)),
		newTool("get_wallet", "Get my characters' wallet balances, what they earned and spent by type over some days, and the latest wallet journal entries. "+
			"The text in entries can be written by other players.",
			Public, guarded(d, "get_wallet", d.getWallet)),
		newTool("get_market_activity", "Get my characters' open market orders and how they stand against current Jita prices, orders that ended, "+
			"and what was bought, sold and earned per item over some days.",
			Public, guarded(d, "get_market_activity", d.getMarketActivity)),
		newTool("get_contracts", "Get my characters' contracts with their items, who they are with, prices and when they expire. Shows open ones unless told otherwise. "+
			"Titles are written by the issuer, who can be another player.",
			Public, guarded(d, "get_contracts", d.getContracts)),
		newTool("get_prices", "Get current market prices of up to 50 items in a region, solar system, station or trade hub, Jita by default: lowest sell and highest buy price, how many are on offer, the orders and where they are, what buying the quantity costs, and EVE's average. "+
			"Also adds up a pasted list of items with quantities or a whole EFT-format fit.",
			Public, guarded(d, "get_prices", d.getPrices)),
	}
}

// gather finds the characters an argument means, brings their data up to date
// as far as refreshBudget allows, and returns those that have it all. notes
// tell what is missing for the others.
func (d *deps) gather(ctx context.Context, arg string, endpoints ...string) (chars []store.Character, asOf string, notes []string, err error) {
	all, err := d.resolve(ctx, arg)
	if err != nil {
		return nil, never, nil, err
	}
	if len(all) == 0 {
		return nil, never, nil, userError("no characters are signed in yet")
	}
	rctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	d.refreshAll(rctx, all, endpoints...)
	var oldest time.Time
	for _, c := range all {
		at, err := d.synced(ctx, c, endpoints...)
		var ue userError
		if errors.As(err, &ue) {
			notes = append(notes, ue.Error())
			continue
		}
		if err != nil {
			return nil, never, nil, err
		}
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
		chars = append(chars, c)
	}
	if oldest.IsZero() {
		return nil, never, notes, nil
	}
	return chars, rfc3339(oldest), notes, nil
}

// synced is when the oldest of a character's endpoints was synced, or a
// userError about the first that never was.
func (d *deps) synced(ctx context.Context, c store.Character, endpoints ...string) (oldest time.Time, err error) {
	states, err := d.st.ListSyncState(ctx, c.ID)
	if err != nil {
		return oldest, err
	}
	for _, ep := range endpoints {
		if err := d.available(c, ep); err != nil {
			return oldest, err
		}
		i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == ep })
		if i < 0 || states[i].LastOK.IsZero() {
			return oldest, d.missing(ctx, c, ep)
		}
		if oldest.IsZero() || states[i].LastOK.Before(oldest) {
			oldest = states[i].LastOK
		}
	}
	return oldest, nil
}

// recordsAs decodes a kind's records, newest first.
func recordsAs[T any](ctx context.Context, d *deps, charID int64, kind string, since time.Time) ([]T, error) {
	list, err := d.st.Records(ctx, charID, kind, since, 0)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(list))
	for i, r := range list {
		if err := json.Unmarshal(r.Body, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// storedDoc is a document as it is stored, or the zero value.
func storedDoc[T any](ctx context.Context, d *deps, charID int64, name string) (v T, err error) {
	if _, err = d.st.Document(ctx, charID, name, &v); errors.Is(err, store.ErrNotFound) {
		err = nil
	}
	return v, err
}

// averages is EVE's average prices, nil when there are none now.
func (d *deps) averages(ctx context.Context) map[int32]float64 {
	m, err := d.market.Averages(ctx)
	if err != nil && d.log != nil {
		d.log.Warn("no average prices", "err", err)
	}
	return m
}

// lookUp is Names as far as they are known; without an answer an ID is missing.
func (d *deps) lookUp(ctx context.Context, charID int64, ids []int64) map[int64]store.Name {
	if len(ids) == 0 {
		return nil
	}
	names, err := d.esi.Names(ctx, charID, ids)
	if err != nil && d.log != nil {
		d.log.Warn("names not looked up", "err", err)
	}
	return names
}

// place is where something is. System is only known for structures; the names
// of stations have it in them. Kind is what EVE calls it: station, structure,
// solar_system, or "" for what has no name or is nowhere to fly to.
type place struct{ Name, System, Kind string }

func (p place) matches(filter string) bool {
	return contains(p.Name, filter) || contains(p.System, filter)
}

// addPlaces looks up stations, structures and solar systems that are not in
// known yet, or only without a name.
func (d *deps) addPlaces(ctx context.Context, charID int64, ids []int64, known map[int64]place) {
	var ask, systems []int64
	for _, id := range ids {
		if id == assetSafety {
			known[id] = place{Name: "Asset Safety"}
		} else if p, ok := known[id]; id > 0 && (!ok || p.Name == "unknown structure") {
			ask = append(ask, id)
		}
	}
	names := d.lookUp(ctx, charID, ask)
	for _, id := range ask {
		if s := names[id].SystemID; s > 0 {
			systems = append(systems, s)
		}
	}
	systemNames := d.lookUp(ctx, charID, systems)
	for _, id := range ask {
		n := names[id]
		p := place{Name: security.Sanitize(n.Name), System: security.Sanitize(systemNames[n.SystemID].Name)}
		switch {
		case p.Name == "" && id >= playerPlace:
			p.Name = "unknown structure"
		case p.Name == "":
			p.Name = fmt.Sprintf("location %d", id)
		case n.Category == "solar_system":
			p.Name += " (in space)"
		}
		if n.Name != "" {
			p.Kind = n.Category
		}
		known[id] = p
	}
}

// contains ignores case; "" is in everything.
func contains(text, filter string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(strings.TrimSpace(filter)))
}

// within is n, def when it was not given, and at most most.
func within(n, def, most int) int {
	if n <= 0 {
		return def
	}
	return min(n, most)
}

// capped cuts a list and says how many are left out. It never returns nil,
// which would be null in JSON.
func capped[T any](list []T, n int) ([]T, int) {
	if len(list) > n {
		return list[:n], len(list) - n
	}
	if list == nil {
		list = []T{}
	}
	return list, 0
}

// isk rounds to 0.01 ISK.
func isk(v float64) float64 { return math.Round(v*100) / 100 }

type worthIn struct {
	Characters string `json:"characters,omitempty" jsonschema:"a character name, an account label, or all (the default)"`
	Days       int    `json:"days,omitempty" jsonschema:"also give the history of this many days, up to 365"`
}

type worthParts struct {
	Total      float64 `json:"total"`
	Wallet     float64 `json:"wallet"`
	Assets     float64 `json:"assets"`
	SellOrders float64 `json:"sell_orders"`
	BuyEscrow  float64 `json:"buy_order_escrow"`
	Contracts  float64 `json:"contracts" jsonschema:"items in my own open contracts"`
}

func partsOf(n esidata.NetWorth) worthParts {
	return worthParts{isk(n.Total), isk(n.Wallet), isk(n.Assets), isk(n.SellOrders), isk(n.BuyEscrow), isk(n.Contracts)}
}

type worthCharacter struct {
	Character string `json:"character"`
	worthParts
	Change   map[string]float64 `json:"change,omitempty" jsonschema:"since 1d, 7d and 30d ago; absent where there is no record"`
	DataAsOf string             `json:"data_as_of"`
}

type worthDay struct {
	Date       string  `json:"date"`
	Total      float64 `json:"total"`
	Characters int     `json:"characters" jsonschema:"how many characters are in the total"`
}

type worthOut struct {
	worthParts
	Change     map[string]float64 `json:"change,omitempty" jsonschema:"since 1d, 7d and 30d ago; only given when it is known for every character listed"`
	Characters []worthCharacter   `json:"characters"`
	History    []worthDay         `json:"history,omitempty"`
	NotCounted string             `json:"not_counted"`
	Notes      []string           `json:"notes,omitempty"`
	DataAsOf   string             `json:"data_as_of"`
}

// changeDays are how far back a change is told.
var changeDays = []int{1, 7, 30}

// netWorth is what one character is worth now, brought up to date first. A
// userError says why it is not known.
func (d *deps) netWorth(ctx context.Context, c store.Character) (n esidata.NetWorth, asOf time.Time, err error) {
	rctx, cancel := context.WithTimeout(ctx, refreshBudget)
	defer cancel()
	d.refreshAll(rctx, []store.Character{c}, syncer.NetWorthOf...)
	return d.storedNetWorth(ctx, c)
}

func (d *deps) storedNetWorth(ctx context.Context, c store.Character) (n esidata.NetWorth, asOf time.Time, err error) {
	if asOf, err = d.synced(ctx, c, syncer.NetWorthOf...); err != nil {
		return n, asOf, err
	}
	prices := d.averages(ctx)
	if len(prices) == 0 {
		return n, asOf, userError(noPrices)
	}
	n, missing, err := syncer.NetWorth(ctx, d.st, c.ID, prices)
	if err == nil && missing != "" {
		err = d.missing(ctx, c, missing)
	}
	return n, asOf, err
}

// worthHistory is a character's recorded net worth by day (syncer.Day) for so
// many days back.
func (d *deps) worthHistory(ctx context.Context, charID int64, days int) (map[int64]float64, error) {
	list, err := d.st.Records(ctx, charID, "net_worth", d.now().AddDate(0, 0, -days-worthGap-1), 0)
	if err != nil {
		return nil, err
	}
	out := map[int64]float64{}
	for _, r := range list {
		var n esidata.NetWorth
		if err := json.Unmarshal(r.Body, &n); err != nil {
			return nil, err
		}
		out[r.ID] = n.Total
	}
	return out, nil
}

// worthGap is for how many days without a record the one before still counts.
const worthGap = 2

func worthOn(history map[int64]float64, day int64) (float64, bool) {
	for i := range int64(worthGap + 1) {
		if v, ok := history[day-i]; ok {
			return v, true
		}
	}
	return 0, false
}

func (d *deps) getNetWorth(ctx context.Context, in worthIn) (worthOut, error) {
	out := worthOut{Characters: []worthCharacter{}, NotCounted: "blueprint copies (they have no market price), skill points, implants in use, " +
		"packages in courier contracts and their collateral, rewards and bids already paid into contracts, what EVE's API does not show such as PLEX in the vault, and what belongs to a corporation. " +
		"Something put up for sale or into a contract within the last hour may count twice, because EVE updates assets only once an hour"}
	if len(d.averages(ctx)) == 0 {
		return out, userError(noPrices)
	}
	chars, asOf, notes, err := d.gather(ctx, in.Characters, syncer.NetWorthOf...)
	if err != nil {
		return out, err
	}
	out.DataAsOf = asOf
	days := min(max(in.Days, 0), 365)
	today := syncer.Day(d.now())
	var sum esidata.NetWorth
	histories := make([]map[int64]float64, 0, len(chars))
	change, counted := map[string]float64{}, map[string]int{}
	for _, c := range chars {
		n, at, err := d.storedNetWorth(ctx, c)
		var ue userError
		if errors.As(err, &ue) {
			notes = append(notes, ue.Error())
			continue
		}
		if err != nil {
			return out, err
		}
		h, err := d.worthHistory(ctx, c.ID, max(days, changeDays[len(changeDays)-1]))
		if err != nil {
			return out, err
		}
		histories = append(histories, h)
		w := worthCharacter{Character: security.Sanitize(c.Name), worthParts: partsOf(n), Change: map[string]float64{}, DataAsOf: rfc3339(at)}
		for _, ago := range changeDays {
			if then, ok := worthOn(h, today-int64(ago)); ok {
				k := fmt.Sprintf("%dd", ago)
				w.Change[k] = isk(n.Total - then)
				change[k] += n.Total - then
				counted[k]++
			}
		}
		if n.UnknownContracts > 0 {
			notes = append(notes, fmt.Sprintf("the items of %d open contracts of %s are not known yet and not counted", n.UnknownContracts, w.Character))
		}
		out.Characters = append(out.Characters, w)
		sum.Total += n.Total
		sum.Wallet += n.Wallet
		sum.Assets += n.Assets
		sum.SellOrders += n.SellOrders
		sum.BuyEscrow += n.BuyEscrow
		sum.Contracts += n.Contracts
	}
	out.worthParts, out.Notes, out.Change = partsOf(sum), notes, map[string]float64{}
	for k, v := range change {
		if counted[k] == len(out.Characters) {
			out.Change[k] = isk(v)
		}
	}
	slices.SortFunc(out.Characters, func(a, b worthCharacter) int { return cmp.Compare(b.Total, a.Total) })
	for day := today - int64(days) + 1; days > 0 && day <= today; day++ {
		w := worthDay{Date: time.Unix(day*24*60*60, 0).UTC().Format(time.DateOnly)}
		for _, h := range histories {
			if v, ok := worthOn(h, day); ok {
				w.Total += v
				w.Characters++
			}
		}
		if w.Total = isk(w.Total); w.Characters > 0 {
			out.History = append(out.History, w)
		}
	}
	return out, nil
}
