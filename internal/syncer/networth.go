package syncer

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Coop25/eve-mcp/internal/esi"
	"github.com/Coop25/eve-mcp/internal/esidata"
	"github.com/Coop25/eve-mcp/internal/store"
)

// Prices is EVE's average price of every item.
type Prices interface {
	Averages(ctx context.Context) (map[int32]float64, error)
}

// NetWorthOf are the endpoints a net worth is made of.
var NetWorthOf = []string{"wallet", "assets", "orders", "contracts"}

// tooOld is when data no longer tells what a character owns today.
const tooOld = 6 * time.Hour

// Day is a time's day as the ID of a net worth record.
func Day(t time.Time) int64 { return t.Unix() / (24 * 60 * 60) }

// NetWorth sums up what is stored of a character. missing names an endpoint
// that has not been synced yet, without which there is no answer. EVE's list of
// assets has neither what is in sell orders nor what is in contracts, so nothing
// counts twice. What is the corporation's is left out.
func NetWorth(ctx context.Context, st *store.User, charID int64, prices map[int32]float64) (n esidata.NetWorth, missing string, err error) {
	var assets esidata.Assets
	var orders []esidata.Order
	var listed []int64
	for i, v := range []any{&n.Wallet, &assets, &orders, &listed} {
		if _, err := st.Document(ctx, charID, NetWorthOf[i], v); errors.Is(err, store.ErrNotFound) {
			return n, NetWorthOf[i], nil
		} else if err != nil {
			return n, "", err
		}
	}
	for _, a := range assets.Items {
		if a.BlueprintCopy != nil && *a.BlueprintCopy {
			n.BlueprintCopies++
			continue
		}
		n.Assets += prices[a.TypeID] * float64(a.Quantity)
	}
	for _, o := range orders {
		switch {
		case o.IsCorporation:
		case o.IsBuy:
			n.BuyEscrow += o.Escrow
		default:
			n.SellOrders += o.Price * float64(o.VolumeRemain)
		}
	}
	for _, id := range listed {
		r, err := st.Record(ctx, charID, "contract", id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return n, "", err
		}
		var c esidata.Contract
		if err := json.Unmarshal(r.Body, &c); err != nil {
			return n, "", err
		}
		if c.Status != "outstanding" || c.IssuerID != charID || c.ForCorporation || c.Type != "item_exchange" && c.Type != "auction" {
			continue
		}
		items, ok, err := ContractItems(ctx, st, charID, id)
		if err != nil {
			return n, "", err
		}
		if !ok {
			n.UnknownContracts++
			continue
		}
		value, copies := ItemsValue(items, prices)
		n.Contracts += value
		n.BlueprintCopies += copies
	}
	n.Total = n.Wallet + n.Assets + n.SellOrders + n.BuyEscrow + n.Contracts
	return n, "", nil
}

// ContractItems returns a contract's items; ok is false when they are not known.
func ContractItems(ctx context.Context, st *store.User, charID, contractID int64) (items []esidata.ContractItem, ok bool, err error) {
	r, err := st.Record(ctx, charID, "contract_items", contractID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var v esidata.ContractItems
	err = json.Unmarshal(r.Body, &v)
	return v.Items, err == nil && !v.Unavailable, err
}

// ItemsValue is what the issuer put into a contract is worth. Blueprint copies
// have no market price and are only counted.
func ItemsValue(items []esidata.ContractItem, prices map[int32]float64) (value float64, copies int) {
	for _, i := range items {
		switch {
		case !i.Included:
		case i.RawQuantity == -2:
			copies++
		default:
			value += prices[i.TypeID] * float64(i.Quantity)
		}
	}
	return value, copies
}

// recordNetWorth keeps one record a day; the last one of the day stays.
func recordNetWorth(ctx context.Context, f *Fetch) (esi.Meta, error) {
	meta := esi.Meta{Expires: f.Now.Add(f.ep.Every)}
	if f.w.Prices == nil {
		return meta, nil
	}
	states, err := f.Store.ListSyncState(ctx, f.Char.ID)
	if err != nil {
		return meta, err
	}
	for _, name := range NetWorthOf {
		i := slices.IndexFunc(states, func(s store.SyncState) bool { return s.Endpoint == name })
		if i < 0 || f.Now.Sub(states[i].LastOK) > tooOld {
			return meta, nil
		}
	}
	prices, err := f.w.Prices.Averages(ctx)
	if err != nil {
		return meta, err
	}
	if len(prices) == 0 {
		return meta, nil
	}
	n, missing, err := NetWorth(ctx, f.Store, f.Char.ID, prices)
	if err != nil || missing != "" {
		return meta, err
	}
	body, err := json.Marshal(n)
	if err != nil {
		return meta, err
	}
	return meta, f.Record(ctx, "net_worth", []store.Record{{ID: Day(f.Now), At: f.Now, Body: body}})
}
