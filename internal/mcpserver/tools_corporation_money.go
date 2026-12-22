package mcpserver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/security"
	"github.com/Coop25/eve-mcp/internal/store"
	"github.com/Coop25/eve-mcp/internal/syncer"
)

const (
	corpMaxContractItems = 10
	corpMaxTrades        = 30
)

type corpWalletsIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Division    int    `json:"division,omitempty" jsonschema:"only this wallet division, 1 to 7"`
	Days        int    `json:"days,omitempty" jsonschema:"how many days back, default 30, at most 365"`
	Filter      string `json:"filter,omitempty" jsonschema:"only journal entries whose type, description or reason contains this text"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most entries to list, default 50, at most 200"`
}

type corpBalance struct {
	Division int     `json:"division"`
	Name     string  `json:"name"`
	Balance  float64 `json:"balance"`
}

type corpFlow struct {
	Type     string  `json:"type"`
	Income   float64 `json:"income"`
	Spending float64 `json:"spending"`
	Entries  int     `json:"entries"`
}

type corpEntry struct {
	Time        string   `json:"time"`
	Division    int      `json:"division"`
	Type        string   `json:"type"`
	Amount      float64  `json:"amount"`
	Balance     *float64 `json:"balance,omitempty"`
	From        string   `json:"from,omitempty"`
	To          string   `json:"to,omitempty"`
	Description string   `json:"description"`
	Reason      string   `json:"reason,omitempty" jsonschema:"written by a player"`
}

type corpWalletsOut struct {
	corpHead
	Balances []corpBalance `json:"balances"`
	Total    float64       `json:"total_balance"`
	Days     int           `json:"days"`
	Income   float64       `json:"income" jsonschema:"over those days, for the entries that match; without transfers between divisions"`
	Spending float64       `json:"spending"`
	Internal float64       `json:"moved_between_divisions" jsonschema:"with division: what came in from the others, less what went to them"`
	ByType   []corpFlow    `json:"by_type"`
	Entries  []corpEntry   `json:"entries"`
	Omitted  int           `json:"omitted"`
	First    string        `json:"first_entry,omitempty" jsonschema:"the oldest matching entry; EVE gives only 30 days before the first sync"`
}

func (d *deps) corpWallets(ctx context.Context, in corpWalletsIn) (corpWalletsOut, error) {
	out := corpWalletsOut{corpHead: corpHead{Notes: []string{}}, Balances: []corpBalance{}, ByType: []corpFlow{}, Entries: []corpEntry{}}
	kinds := syncer.CorpDivisionKinds("corp_journal")
	if in.Division < 0 || in.Division > len(kinds) {
		return out, userErrorf("division is a number from 1 to %d", len(kinds))
	}
	v, err := d.openCorp(ctx, in.Corporation, "corp_wallets", "corp_divisions", "corp_journal")
	if err != nil {
		return out, err
	}
	defer v.stop()
	wallets, _, err := corpDoc[[]esidata.CorpWallet](ctx, v, "corp_wallets")
	if err != nil {
		return out, err
	}
	_, walletName, err := v.divisions(ctx)
	if err != nil {
		return out, err
	}
	slices.SortFunc(wallets, func(a, b esidata.CorpWallet) int { return cmp.Compare(a.Division, b.Division) })
	for _, w := range wallets {
		if in.Division == 0 || in.Division == w.Division {
			out.Balances = append(out.Balances, corpBalance{w.Division, walletName(w.Division), isk(w.Balance)})
			out.Total += w.Balance
		}
	}

	type entry struct {
		esidata.JournalEntry
		division int
	}
	var since time.Time
	since, out.Days = v.corpDays(in.Days)
	var entries []entry
	for i, kind := range kinds {
		if in.Division != 0 && in.Division != i+1 {
			continue
		}
		list, ok, err := corpRecords[esidata.JournalEntry](ctx, v, "corp_journal", kind, since)
		if err != nil {
			return out, err
		}
		if !ok {
			break
		}
		for _, e := range list {
			if corpMatches(in.Filter, e.RefType, corpRoleNames([]string{e.RefType}, ""), e.Description, e.Reason) {
				entries = append(entries, entry{e, i + 1})
			}
		}
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return b.Date.Compare(a.Date) })
	flows := map[string]*corpFlow{}
	for _, e := range entries {
		if e.FirstPartyID == v.id && e.SecondPartyID == v.id {
			// Of all divisions, each transfer is there twice.
			if in.Division == 0 {
				out.Internal += max(e.Amount, 0)
			} else {
				out.Internal += e.Amount
			}
			continue
		}
		f := flows[e.RefType]
		if f == nil {
			f = &corpFlow{Type: corpRoleNames([]string{e.RefType}, "")}
			flows[e.RefType] = f
		}
		f.Entries++
		f.Income += max(e.Amount, 0)
		f.Spending += max(-e.Amount, 0)
	}
	for _, f := range flows {
		out.Income += f.Income
		out.Spending += f.Spending
		out.ByType = append(out.ByType, corpFlow{f.Type, isk(f.Income), isk(f.Spending), f.Entries})
	}
	slices.SortFunc(out.ByType, func(a, b corpFlow) int {
		return cmp.Or(cmp.Compare(b.Income+b.Spending, a.Income+a.Spending), cmp.Compare(a.Type, b.Type))
	})
	out.Total, out.Income, out.Spending, out.Internal = isk(out.Total), isk(out.Income), isk(out.Spending), isk(out.Internal)
	if len(entries) > 0 {
		out.First = rfc3339(entries[len(entries)-1].Date)
	}
	entries, out.Omitted = capped(entries, corpRows(in.Limit))
	var ids []int64
	for _, e := range entries {
		ids = append(ids, e.FirstPartyID, e.SecondPartyID)
	}
	name := v.names(ids)
	for _, e := range entries {
		out.Entries = append(out.Entries, corpEntry{Time: rfc3339(e.Date), Division: e.division, Type: corpRoleNames([]string{e.RefType}, ""), Amount: e.Amount, Balance: e.Balance,
			From: name(e.FirstPartyID), To: name(e.SecondPartyID), Description: security.Sanitize(e.Description), Reason: security.Sanitize(e.Reason)})
	}
	out.corpHead, err = v.finish(ctx)
	return out, err
}

// divisions are the names of hangars and wallets. EVE only tells those that
// were changed, and only to directors.
func (v *corpView) divisions(ctx context.Context) (hangar, wallet func(int) string, err error) {
	ep, _ := syncer.Find("corp_divisions")
	holders, err := v.holders(ctx, ep)
	if err != nil {
		return nil, nil, err
	}
	var doc esidata.CorpDivisions
	if len(holders) > 0 { // else the numbers will do
		if doc, _, err = corpDoc[esidata.CorpDivisions](ctx, v, "corp_divisions"); err != nil {
			return nil, nil, err
		}
	}
	of := func(list []esidata.CorpDivision, first string) func(int) string {
		return func(n int) string {
			for _, d := range list {
				if d.Division == n && d.Name != "" {
					return security.Sanitize(d.Name)
				}
			}
			if n == 1 && first != "" {
				return first
			}
			return fmt.Sprintf("Division %d", n)
		}
	}
	return of(doc.Hangar, ""), of(doc.Wallet, "Master Wallet"), nil
}

type corpAssetsIn struct {
	Corporation  string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Item         string `json:"item,omitempty" jsonschema:"only items whose name, or the name of the ship or container itself, contains this text"`
	Location     string `json:"location,omitempty" jsonschema:"only in stations, structures and systems whose name contains this text"`
	Division     string `json:"division,omitempty" jsonschema:"only in this hangar division: its number or name"`
	ContainerLog bool   `json:"container_log,omitempty" jsonschema:"also list the last week and more of audit log containers"`
	Limit        int    `json:"limit,omitempty" jsonschema:"most rows to list, default 50, at most 200"`
}

type corpAssetOut struct {
	Item      string  `json:"item"`
	Quantity  int64   `json:"quantity"`
	Value     float64 `json:"value"`
	Location  string  `json:"location"`
	Division  string  `json:"division,omitempty"`
	Container string  `json:"container,omitempty" jsonschema:"the ship or container it is in"`
	Copy      bool    `json:"blueprint_copy,omitempty"`
}

type corpPlaceOut struct {
	Location string  `json:"location"`
	Stacks   int     `json:"stacks"`
	Value    float64 `json:"value"`
}

type corpLogOut struct {
	Time      string `json:"time"`
	Who       string `json:"who"`
	Action    string `json:"action"`
	Item      string `json:"item,omitempty"`
	Quantity  int64  `json:"quantity,omitempty"`
	Container string `json:"container"`
	Location  string `json:"location"`
	Division  string `json:"division,omitempty"`
}

type corpAssetsOut struct {
	corpHead
	Stacks      int            `json:"stacks" jsonschema:"how many stacks match"`
	Quantity    int64          `json:"quantity"`
	Value       float64        `json:"value" jsonschema:"by EVE's average prices; blueprint copies count as 0"`
	ByLocation  []corpPlaceOut `json:"by_location"`
	Items       []corpAssetOut `json:"items" jsonschema:"the same items in the same place added up, most valuable first"`
	Omitted     int            `json:"omitted"`
	Log         []corpLogOut   `json:"container_log,omitempty"`
	OmittedLogs int            `json:"container_log_omitted,omitempty"`
}

// corpHangar is the division a location flag means, 0 for none.
func corpHangar(flag string) int {
	n := 0
	if s, ok := strings.CutPrefix(flag, "CorpSAG"); ok {
		_, _ = fmt.Sscanf(s, "%d", &n)
	}
	return n
}

// corpPlace is where an asset is in the end.
type corpPlace struct {
	root      int64 // station, structure or system
	division  int
	container int64 // the item it is directly in, 0 for none
}

const (
	corpOffice = 27
	// corpDeepest is deeper than anything in EVE can be nested.
	corpDeepest = 10
)

func corpPlaceOf(a esidata.Asset, items map[int64]esidata.Asset) corpPlace {
	p := corpPlace{root: a.LocationID, division: corpHangar(a.LocationFlag)}
	for i := range corpDeepest {
		in, ok := items[p.root]
		if !ok {
			break
		}
		if i == 0 && in.TypeID != corpOffice {
			p.container = in.ItemID
		}
		p.root = in.LocationID
		if p.division == 0 {
			p.division = corpHangar(in.LocationFlag)
		}
	}
	return p
}

func (d *deps) corpSearchAssets(ctx context.Context, in corpAssetsIn) (corpAssetsOut, error) {
	out := corpAssetsOut{corpHead: corpHead{Notes: []string{}}, ByLocation: []corpPlaceOut{}, Items: []corpAssetOut{}}
	endpoints := []string{"corp_assets", "corp_divisions"}
	if in.ContainerLog {
		endpoints = append(endpoints, "corp_container_logs")
	}
	v, err := d.openCorp(ctx, in.Corporation, endpoints...)
	if err != nil {
		return out, err
	}
	defer v.stop()
	assets, _, err := corpDoc[esidata.Assets](ctx, v, "corp_assets")
	if err != nil {
		return out, err
	}
	hangarName, _, err := v.divisions(ctx)
	if err != nil {
		return out, err
	}
	var logs []esidata.CorpContainerLog
	if in.ContainerLog {
		if logs, _, err = corpRecords[esidata.CorpContainerLog](ctx, v, "corp_container_logs", "corp_container_logs", time.Time{}); err != nil {
			return out, err
		}
	}
	types := map[int32]bool{}
	items := make(map[int64]esidata.Asset, len(assets.Items))
	for _, a := range assets.Items {
		items[a.ItemID] = a
		types[a.TypeID] = true
	}
	for _, l := range logs {
		types[l.TypeID], types[l.ContainerTypeID] = true, true
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}
	itemName := func(id int64, typeID int32) string { // a ship or container
		if n := assets.Names[id]; n != "" {
			return security.Sanitize(n) + " (" + typeName(typeID) + ")"
		}
		return typeName(typeID)
	}
	places := make([]corpPlace, len(assets.Items))
	var roots []int64
	for i, a := range assets.Items {
		places[i] = corpPlaceOf(a, items)
		roots = append(roots, places[i].root)
	}
	placeOfLog := func(l esidata.CorpContainerLog) corpPlace {
		return corpPlaceOf(esidata.Asset{LocationID: l.LocationID, LocationFlag: l.LocationFlag}, items)
	}
	for _, l := range logs {
		roots = append(roots, placeOfLog(l).root)
	}
	at := map[int64]place{}
	d.addPlaces(v.fresh, v.chars[0].ID, roots, at)
	placeName := func(id int64) string { return at[id].Name }
	division := func(n int) string {
		if n == 0 {
			return ""
		}
		return hangarName(n)
	}
	inPlace := func(p corpPlace) bool {
		want := strings.TrimSpace(in.Division)
		return at[p.root].matches(in.Location) &&
			(want == "" || p.division != 0 && (want == fmt.Sprint(p.division) || strings.EqualFold(want, division(p.division))))
	}

	prices := v.prices()
	type rowKey struct {
		typeID int32
		place  corpPlace
		copy   bool
		name   string
	}
	rows := map[rowKey]*corpAssetOut{}
	byPlace := map[int64]*corpPlaceOut{}
	for i, a := range assets.Items {
		p := places[i]
		if a.TypeID == corpOffice || !inPlace(p) || !corpMatches(in.Item, itemName(a.ItemID, a.TypeID)) {
			continue
		}
		value := 0.0
		copied := a.BlueprintCopy != nil && *a.BlueprintCopy
		if !copied {
			value = prices[a.TypeID] * float64(a.Quantity)
		}
		out.Stacks++
		out.Quantity += a.Quantity
		out.Value += value
		k := rowKey{a.TypeID, p, copied, assets.Names[a.ItemID]}
		if rows[k] == nil {
			rows[k] = &corpAssetOut{Item: itemName(a.ItemID, a.TypeID), Location: placeName(p.root), Division: division(p.division), Copy: copied}
			if c, ok := items[p.container]; ok {
				rows[k].Container = itemName(c.ItemID, c.TypeID)
			}
		}
		rows[k].Quantity += a.Quantity
		rows[k].Value += value
		if byPlace[p.root] == nil {
			byPlace[p.root] = &corpPlaceOut{Location: placeName(p.root)}
		}
		byPlace[p.root].Stacks++
		byPlace[p.root].Value += value
	}
	for _, r := range rows {
		r.Value = isk(r.Value)
		out.Items = append(out.Items, *r)
	}
	slices.SortFunc(out.Items, func(a, b corpAssetOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Item, b.Item), cmp.Compare(a.Location, b.Location), cmp.Compare(a.Division, b.Division), cmp.Compare(a.Container, b.Container))
	})
	out.Items, out.Omitted = capped(out.Items, corpRows(in.Limit))
	for _, p := range byPlace {
		p.Value = isk(p.Value)
		out.ByLocation = append(out.ByLocation, *p)
	}
	slices.SortFunc(out.ByLocation, func(a, b corpPlaceOut) int {
		return cmp.Or(cmp.Compare(b.Value, a.Value), cmp.Compare(a.Location, b.Location))
	})
	out.ByLocation, _ = capped(out.ByLocation, corpDefaultRows)
	out.Value = isk(out.Value)

	logs = slices.DeleteFunc(logs, func(l esidata.CorpContainerLog) bool {
		return !inPlace(placeOfLog(l)) || !corpMatches(in.Item, typeName(l.TypeID), itemName(l.ContainerID, l.ContainerTypeID))
	})
	logs, out.OmittedLogs = capped(logs, corpRows(in.Limit))
	who := v.names(corpIDs(logs, func(l esidata.CorpContainerLog) int64 { return l.CharacterID }))
	for _, l := range logs {
		p := placeOfLog(l)
		row := corpLogOut{Time: rfc3339(l.Time), Who: who(l.CharacterID), Action: corpRoleNames([]string{l.Action}, ""), Quantity: l.Quantity,
			Container: itemName(l.ContainerID, l.ContainerTypeID), Location: placeName(p.root), Division: division(p.division)}
		if l.TypeID != 0 {
			row.Item = typeName(l.TypeID)
		}
		out.Log = append(out.Log, row)
	}
	out.corpHead, err = v.finish(ctx)
	return out, err
}

func (v *corpView) typeNames(ctx context.Context, types map[int32]bool) (func(int32) string, error) {
	ids := make([]int32, 0, len(types))
	for id := range types {
		ids = append(ids, id)
	}
	return typeNames(ctx, v.d.ref, ids, func(id int32) int32 { return id })
}

type corpMarketIn struct {
	Corporation string `json:"corporation,omitempty" jsonschema:"corporation name; needed only when my characters are in several"`
	Filter      string `json:"filter,omitempty" jsonschema:"only orders, trades and contracts with an item or title that contains this text"`
	Days        int    `json:"days,omitempty" jsonschema:"how many days back for trades and for what is over, default 30, at most 365"`
	Limit       int    `json:"limit,omitempty" jsonschema:"most rows in each list, default 50, at most 200"`
}

type corpOrderOut struct {
	Item     string  `json:"item"`
	Side     string  `json:"side" jsonschema:"buy or sell"`
	Price    float64 `json:"price"`
	Remain   int64   `json:"volume_remain"`
	Total    int64   `json:"volume_total"`
	Location string  `json:"location"`
	Expires  string  `json:"expires"`
	Division int     `json:"wallet_division"`
	IssuedBy string  `json:"issued_by,omitempty"`
}

type corpTradeOut struct {
	Item   string  `json:"item"`
	Bought int64   `json:"bought"`
	Spent  float64 `json:"spent"`
	Sold   int64   `json:"sold"`
	Earned float64 `json:"earned"`
}

type corpContractItemOut struct {
	Item     string `json:"item"`
	Quantity int64  `json:"quantity"`
	Wanted   bool   `json:"wanted,omitempty" jsonschema:"asked for, not given"`
}

type corpContractOut struct {
	Type       string                `json:"type"`
	Status     string                `json:"status"`
	Title      string                `json:"title,omitempty" jsonschema:"written by the issuer"`
	Issuer     string                `json:"issuer"`
	IssuerCorp string                `json:"issuer_corporation"`
	Assignee   string                `json:"assignee,omitempty"`
	Acceptor   string                `json:"acceptor,omitempty"`
	Price      float64               `json:"price,omitempty"`
	Reward     float64               `json:"reward,omitempty"`
	Collateral float64               `json:"collateral,omitempty"`
	Volume     float64               `json:"volume,omitempty"`
	From       string                `json:"from,omitempty"`
	To         string                `json:"to,omitempty"`
	Issued     string                `json:"issued"`
	Expires    string                `json:"expires"`
	Completed  string                `json:"completed,omitempty"`
	Items      []corpContractItemOut `json:"items,omitempty"`
	MoreItems  int                   `json:"items_omitted,omitempty"`
}

type corpMarketOut struct {
	corpHead
	Days             int               `json:"days"`
	SellOrdersValue  float64           `json:"sell_orders_value" jsonschema:"of what is still for sale, at the asked price"`
	BuyOrdersEscrow  float64           `json:"buy_orders_escrow"`
	Orders           []corpOrderOut    `json:"open_orders"`
	OmittedOrders    int               `json:"open_orders_omitted"`
	OrdersEnded      int               `json:"orders_expired_or_cancelled" jsonschema:"ended in those days"`
	Spent            float64           `json:"spent"`
	Earned           float64           `json:"earned"`
	Trades           []corpTradeOut    `json:"trades" jsonschema:"by item, most ISK first"`
	OmittedTrades    int               `json:"trades_omitted"`
	ContractsByState map[string]int    `json:"contracts_by_status"`
	Contracts        []corpContractOut `json:"contracts" jsonschema:"open ones first"`
	OmittedContracts int               `json:"contracts_omitted"`
}

func (d *deps) corpMarket(ctx context.Context, in corpMarketIn) (corpMarketOut, error) {
	out := corpMarketOut{corpHead: corpHead{Notes: []string{}}, Orders: []corpOrderOut{}, Trades: []corpTradeOut{}, ContractsByState: map[string]int{}, Contracts: []corpContractOut{}}
	v, err := d.openCorp(ctx, in.Corporation, "corp_orders", "corp_order_history", "corp_transactions", "corp_contracts")
	if err != nil {
		return out, err
	}
	defer v.stop()
	now := d.now()
	var since time.Time
	since, out.Days = v.corpDays(in.Days)

	orders, _, err := corpDoc[[]esidata.CorpOrder](ctx, v, "corp_orders")
	if err != nil {
		return out, err
	}
	ended, _, err := corpRecords[esidata.CorpOrder](ctx, v, "corp_order_history", "corp_order_history", since)
	if err != nil {
		return out, err
	}
	var trades []esidata.Transaction
	for _, kind := range syncer.CorpDivisionKinds("corp_transactions") {
		l, ok, err := corpRecords[esidata.Transaction](ctx, v, "corp_transactions", kind, since)
		if err != nil {
			return out, err
		}
		if !ok {
			break
		}
		trades = append(trades, l...)
	}
	all, _, err := corpRecords[esidata.Contract](ctx, v, "corp_contracts", "corp_contracts", time.Time{})
	if err != nil {
		return out, err
	}
	listed, _, err := corpDoc[[]int64](ctx, v, "corp_contracts")
	if err != nil {
		return out, err
	}
	open := map[int64]bool{}
	contracts := all[:0]
	for _, c := range all {
		var group string
		c.Status, group = contractState(c, slices.Contains(listed, c.ID), now)
		open[c.ID] = group == "open"
		if open[c.ID] || c.Issued.After(since) || c.Completed != nil && c.Completed.After(since) {
			contracts = append(contracts, c)
		}
	}
	lines := map[int64][]esidata.ContractItem{}
	types := map[int32]bool{}
	for _, c := range contracts {
		if lines[c.ID], err = v.contractItems(ctx, c.ID); err != nil {
			return out, err
		}
		for _, i := range lines[c.ID] {
			types[i.TypeID] = true
		}
	}
	for _, o := range slices.Concat(orders, ended) {
		types[o.TypeID] = true
	}
	for _, t := range trades {
		types[t.TypeID] = true
	}
	typeName, err := v.typeNames(ctx, types)
	if err != nil {
		return out, err
	}

	orders = slices.DeleteFunc(orders, func(o esidata.CorpOrder) bool { return !corpMatches(in.Filter, typeName(o.TypeID)) })
	for _, o := range orders {
		if o.IsBuy {
			out.BuyOrdersEscrow += o.Escrow
		} else {
			out.SellOrdersValue += o.Price * float64(o.VolumeRemain)
		}
	}
	for _, o := range ended {
		if corpMatches(in.Filter, typeName(o.TypeID)) {
			out.OrdersEnded++
		}
	}
	slices.SortStableFunc(orders, func(a, b esidata.CorpOrder) int {
		return cmp.Compare(b.Price*float64(b.VolumeRemain), a.Price*float64(a.VolumeRemain))
	})
	orders, out.OmittedOrders = capped(orders, corpRows(in.Limit))
	byItem := map[int32]*corpTradeOut{}
	for _, t := range trades {
		if !corpMatches(in.Filter, typeName(t.TypeID)) {
			continue
		}
		row := byItem[t.TypeID]
		if row == nil {
			row = &corpTradeOut{Item: typeName(t.TypeID)}
			byItem[t.TypeID] = row
		}
		if isk := t.UnitPrice * float64(t.Quantity); t.IsBuy {
			row.Bought, row.Spent, out.Spent = row.Bought+t.Quantity, row.Spent+isk, out.Spent+isk
		} else {
			row.Sold, row.Earned, out.Earned = row.Sold+t.Quantity, row.Earned+isk, out.Earned+isk
		}
	}
	for _, r := range byItem {
		r.Spent, r.Earned = isk(r.Spent), isk(r.Earned)
		out.Trades = append(out.Trades, *r)
	}
	slices.SortFunc(out.Trades, func(a, b corpTradeOut) int {
		return cmp.Or(cmp.Compare(b.Spent+b.Earned, a.Spent+a.Earned), cmp.Compare(a.Item, b.Item))
	})
	out.Trades, out.OmittedTrades = capped(out.Trades, min(corpRows(in.Limit), corpMaxTrades))
	out.Spent, out.Earned, out.SellOrdersValue, out.BuyOrdersEscrow = isk(out.Spent), isk(out.Earned), isk(out.SellOrdersValue), isk(out.BuyOrdersEscrow)

	contracts = slices.DeleteFunc(contracts, func(c esidata.Contract) bool {
		texts := []string{c.Title}
		for _, i := range lines[c.ID] {
			texts = append(texts, typeName(i.TypeID))
		}
		return !corpMatches(in.Filter, texts...)
	})
	for _, c := range contracts {
		out.ContractsByState[security.Sanitize(c.Status)]++
	}
	slices.SortStableFunc(contracts, func(a, b esidata.Contract) int { return corpFirst(open[a.ID], open[b.ID]) })
	contracts, out.OmittedContracts = capped(contracts, corpRows(in.Limit))

	var ids []int64
	for _, o := range orders {
		ids = append(ids, o.LocationID, o.IssuedBy)
	}
	for _, c := range contracts {
		ids = append(ids, c.IssuerID, c.IssuerCorporationID, c.AssigneeID, c.AcceptorID, c.StartLocationID, c.EndLocationID)
	}
	name := v.names(ids)
	for _, o := range orders {
		out.Orders = append(out.Orders, corpOrderOut{Item: typeName(o.TypeID), Side: side(o.IsBuy), Price: o.Price, Remain: o.VolumeRemain, Total: o.VolumeTotal,
			Location: name(o.LocationID), Expires: rfc3339(o.Issued.AddDate(0, 0, o.Duration)), Division: o.Division, IssuedBy: name(o.IssuedBy)})
	}
	for _, c := range contracts {
		row := corpContractOut{Type: corpRoleNames([]string{c.Type}, ""), Status: security.Sanitize(c.Status), Title: security.Sanitize(c.Title), Issuer: name(c.IssuerID), IssuerCorp: name(c.IssuerCorporationID),
			Assignee: name(c.AssigneeID), Acceptor: name(c.AcceptorID), Price: c.Price, Reward: c.Reward, Collateral: c.Collateral, Volume: c.Volume,
			From: name(c.StartLocationID), To: name(c.EndLocationID), Issued: rfc3339(c.Issued), Expires: rfc3339(c.Expires), Completed: corpTime(c.Completed)}
		if row.To == row.From {
			row.To = ""
		}
		items, more := capped(lines[c.ID], corpMaxContractItems)
		row.MoreItems = more
		for _, i := range items {
			row.Items = append(row.Items, corpContractItemOut{typeName(i.TypeID), i.Quantity, !i.Included})
		}
		out.Contracts = append(out.Contracts, row)
	}
	out.corpHead, err = v.finish(ctx)
	return out, err
}

// contractItems are nil for a contract whose items are not known.
func (v *corpView) contractItems(ctx context.Context, id int64) ([]esidata.ContractItem, error) {
	for _, c := range v.chars {
		r, err := v.d.st.Record(ctx, c.ID, "corp_contract_items", id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var got esidata.ContractItems
		if err := json.Unmarshal(r.Body, &got); err != nil {
			return nil, err
		}
		if !got.Unavailable {
			return got.Items, nil
		}
	}
	return nil, nil
}
