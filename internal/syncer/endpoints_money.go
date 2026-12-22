package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/store"
)

const (
	walletScope   = "esi-wallet.read_character_wallet.v1"
	ordersScope   = "esi-markets.read_character_orders.v1"
	contractScope = "esi-contracts.read_character_contracts.v1"

	// Of what needs a request for each: how many of them one run makes.
	maxNameRequests     = 30
	maxContractItems    = 50
	maxTransactionPages = 20
	maxItemFailures     = 3
	namesAtOnce         = 1000
	// EVE may show later what it refused today.
	refusedLife = 24 * time.Hour
)

// moneyEndpoints are assets, wallet, orders and contracts. Net worth is last,
// since it is made of the others.
var moneyEndpoints = []Endpoint{
	{Name: "assets", Label: "Assets", Group: GroupWealth, Scope: "esi-assets.read_assets.v1", Every: time.Hour, Fetch: fetchAssets},
	{Name: "wallet", Label: "Wallet balance", Group: GroupWealth, Scope: walletScope, Every: 15 * time.Minute, Fetch: doc[float64]("/characters/%d/wallet")},
	{Name: "wallet_journal", Label: "Wallet journal", Group: GroupWealth, Scope: walletScope, Every: time.Hour, Kinds: []string{"wallet_journal"},
		Fetch: history("/characters/%d/wallet/journal", "wallet_journal", func(e esidata.JournalEntry) (int64, time.Time) { return e.ID, e.Date })},
	{Name: "wallet_transactions", Label: "Market transactions", Group: GroupWealth, Scope: walletScope, Every: time.Hour, Kinds: []string{"wallet_transaction"},
		Fetch: fetchTransactions},
	{Name: "orders", Label: "Market orders", Group: GroupWealth, Scope: ordersScope, Every: 30 * time.Minute, Fetch: doc[[]esidata.Order]("/characters/%d/orders")},
	{Name: "order_history", Label: "Ended market orders", Group: GroupWealth, Scope: ordersScope, Every: 6 * time.Hour, Kinds: []string{"order_history"},
		Fetch: fetchOrderHistory},
	{Name: "contracts", Label: "Contracts", Group: GroupWealth, Scope: contractScope, Every: 30 * time.Minute, Kinds: []string{"contract", "contract_items"},
		Fetch: fetchContracts},
	{Name: "net_worth", Label: "Net worth, daily", Group: GroupWealth, Every: 15 * time.Minute, Kinds: []string{"net_worth"}, Fetch: recordNetWorth},
}

func fetchAssets(ctx context.Context, f *Fetch) (esi.Meta, error) {
	items, meta, err := Pages[esidata.Asset](ctx, f, f.base()+"/assets")
	if err != nil {
		return meta, err
	}
	meta.ETag = "" // of the first page only
	var old esidata.Assets
	if _, err := f.Store.Document(ctx, f.Char.ID, f.ep.Name, &old); err != nil && !errors.Is(err, store.ErrNotFound) {
		return meta, err
	}
	a := esidata.Assets{Items: items}
	if a.Items == nil {
		a.Items = []esidata.Asset{}
	}
	nameErr := nameAssets(ctx, f, &a, old)
	if err := f.Put(ctx, a); err != nil {
		return meta, err
	}
	return meta, nameErr
}

// Types is EVE's list of items.
type Types interface {
	TypeByID(ctx context.Context, id int32) (store.RefType, bool, error)
}

// categoryShip and containerGroups are what a player can name.
const categoryShip = 6

var containerGroups = []int32{12, 340, 448, 649}

// nameAssets asks what ships and containers are called. EVE refuses a whole
// list for one item that is gone by now, so such a list is halved. The error is
// only for when EVE limits us; otherwise the names of last time will do.
func nameAssets(ctx context.Context, f *Fetch, a *esidata.Assets, old esidata.Assets) error {
	holds := map[int64]bool{}
	for _, i := range a.Items {
		holds[i.LocationID] = true
	}
	canName := map[int32]bool{}
	a.Names = map[int64]string{}
	var ids []int64
	for _, i := range a.Items {
		if !i.Singleton || i.BlueprintCopy != nil {
			continue
		}
		can, known := canName[i.TypeID]
		if !known && f.w.Types != nil {
			t, ok, err := f.w.Types.TypeByID(ctx, i.TypeID)
			if err != nil {
				return err
			}
			if known = ok; ok {
				can = t.CategoryID == categoryShip || slices.Contains(containerGroups, t.GroupID)
				canName[i.TypeID] = can
			}
		}
		if can || !known && holds[i.ItemID] {
			ids = append(ids, i.ItemID)
			if n := old.Names[i.ItemID]; n != "" {
				a.Names[i.ItemID] = n
			}
		}
	}
	todo := slices.Collect(slices.Chunk(ids, namesAtOnce))
	for n := 0; len(todo) > 0 && n < maxNameRequests; n++ {
		ids, todo = todo[0], todo[1:]
		var got []struct {
			ID   int64  `json:"item_id"`
			Name string `json:"name"`
		}
		_, err := f.Post(ctx, f.base()+"/assets/names", ids, &got)
		var se *esi.StatusError
		var paused *esi.PausedError
		switch {
		case errors.As(err, &paused):
			return err
		case errors.As(err, &se) && se.Status == http.StatusNotFound:
			if half := len(ids) / 2; half > 0 {
				todo = append(todo, ids[:half], ids[half:])
			}
		case err != nil:
			return nil
		}
		for _, g := range got {
			if g.Name == "" || g.Name == "None" { // EVE's word for no name
				delete(a.Names, g.ID)
			} else {
				a.Names[g.ID] = g.Name
			}
		}
	}
	return nil
}

func fetchTransactions(ctx context.Context, f *Fetch) (esi.Meta, error) {
	return walkTransactions(ctx, f, f.base()+"/wallet/transactions", "wallet_transaction")
}

// walkTransactions goes back from the newest until it meets what is stored.
// It stores all at once: after half a walk the next one would stop too early.
func walkTransactions(ctx context.Context, f *Fetch, path, kind string) (esi.Meta, error) {
	var first esi.Meta
	all := map[int64]esidata.Transaction{}
	oldest := int64(0)
	for n := range maxTransactionPages {
		var page []esidata.Transaction
		p := path
		if n > 0 {
			p = fmt.Sprintf("%s?from_id=%d", path, oldest)
		}
		meta, err := f.Get(ctx, p, &page)
		if err != nil {
			return meta, err
		}
		if n == 0 {
			first = meta
			first.ETag = ""
		}
		before := len(all)
		for _, t := range page {
			all[t.ID] = t
			if oldest == 0 || t.ID < oldest {
				oldest = t.ID
			}
		}
		if len(all) == before {
			break
		}
		_, err = f.Store.Record(ctx, f.Char.ID, kind, oldest)
		if err == nil {
			break
		}
		if !errors.Is(err, store.ErrNotFound) {
			return first, err
		}
	}
	records, err := recordsOf(slices.Collect(maps.Values(all)), func(t esidata.Transaction) (int64, time.Time) { return t.ID, t.Date })
	if err != nil {
		return first, err
	}
	return first, f.Record(ctx, kind, records)
}

// orderEnded is when an order ended. EVE does not say when one was filled or
// cancelled. A record keeps the time it was first seen with, which is close
// enough, except for the first ones: they may be months old, and get the time
// they were issued.
func orderEnded(issued time.Time, days int, first bool, now time.Time) time.Time {
	ended := issued.AddDate(0, 0, days)
	switch {
	case !ended.After(now):
		return ended
	case first:
		return issued
	}
	return now
}

func fetchOrderHistory(ctx context.Context, f *Fetch) (esi.Meta, error) {
	first, err := f.first(ctx)
	if err != nil {
		return esi.Meta{}, err
	}
	return history("/characters/%d/orders/history", "order_history", func(o esidata.Order) (int64, time.Time) {
		return o.ID, orderEnded(o.Issued, o.Duration, first, f.Now)
	})(ctx, f)
}

// fetchContracts keeps contracts in the first of the endpoint's kinds, and what
// is in them in the second.
func fetchContracts(ctx context.Context, f *Fetch) (esi.Meta, error) {
	list, meta, err := Pages[esidata.Contract](ctx, f, f.base()+"/contracts")
	if err != nil {
		return meta, err
	}
	meta.ETag = ""
	records, err := recordsOf(list, func(c esidata.Contract) (int64, time.Time) { return c.ID, c.Issued })
	if err != nil {
		return meta, err
	}
	ids := make([]int64, len(list))
	for i, c := range list {
		ids[i] = c.ID
	}
	if err := errors.Join(f.Record(ctx, f.ep.Kinds[0], records), f.Put(ctx, ids)); err != nil {
		return meta, err
	}
	return meta, fetchContractItems(ctx, f, list)
}

// fetchContractItems gets the items of new contracts. They never change.
func fetchContractItems(ctx context.Context, f *Fetch, list []esidata.Contract) error {
	list = slices.Clone(list)
	slices.SortFunc(list, func(a, b esidata.Contract) int { return b.Issued.Compare(a.Issued) })
	var records []store.Record
	var stop error
	asked, failed := 0, 0
	for _, c := range list {
		if c.Type != "item_exchange" && c.Type != "auction" || asked == maxContractItems || failed == maxItemFailures {
			continue
		}
		var have esidata.ContractItems
		r, err := f.Store.Record(ctx, f.Char.ID, f.ep.Kinds[1], c.ID)
		if err == nil {
			err = json.Unmarshal(r.Body, &have)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			stop = err
			break
		}
		if err == nil && (!have.Unavailable || f.Now.Sub(r.At) < refusedLife) {
			continue
		}
		asked++
		got := esidata.ContractItems{Items: []esidata.ContractItem{}}
		_, err = f.Get(ctx, fmt.Sprintf("%s/contracts/%d/items", f.base(), c.ID), &got.Items)
		var se *esi.StatusError
		switch {
		case errors.As(err, &se) && (se.Status == http.StatusForbidden || se.Status == http.StatusNotFound):
			got.Unavailable = true
		case errors.As(err, &se):
			failed++ // the next run tries again
			continue
		case err != nil:
			stop = err
		}
		if stop != nil {
			break
		}
		body, err := json.Marshal(got)
		if err != nil {
			return err
		}
		records = append(records, store.Record{ID: c.ID, At: f.Now, Body: body})
	}
	return errors.Join(stop, f.Record(ctx, f.ep.Kinds[1], records))
}
